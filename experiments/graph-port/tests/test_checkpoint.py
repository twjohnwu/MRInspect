"""S-08、S-09：checkpoint 與續跑（REQ-06）。

一律以子行程執行 python -m graph_port run，對本機的假伺服器。強制結束用真的 SIGKILL，
時機以事件同步：LangGraph 在背景寫 checkpoint，所以要看到完成的 lane 已在檔案裡才結束行程。
"""

import hashlib
import json
import os
import signal
import sqlite3
import subprocess
import sys
import threading
import time
from collections.abc import Callable
from contextlib import closing
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest

from conftest import (
    CASE_ID,
    CASE_LANES,
    FakeProviderServer,
    Hang,
    RecordedRequest,
    Reply,
    write_case_set,
)
from test_parity import (
    case_lines,
    graph_lines,
    helper_environment,
    one_finding_each,
    port_environment,
)
from test_probe import HANG_LIMIT_SECONDS, saved_lanes
from test_providers import FAKE_KEY, PROJECT_DIR, sent_prompt

PROVIDER = "openai"
ALPHA, BETA, GAMMA = CASE_LANES
RUN_TIMEOUT = 60
SERVER_ERROR = Reply(b'{"error": {"message": "fake server error"}}', status=500)
ONE_RUN = ("--runs", "1", "--interval", "0")

# (第幾題, lane) 決定回應。
Answer = Callable[[str, str], Reply | Hang]


def success(lane: str, provider: str = PROVIDER) -> Reply:
    """每個 lane 各一筆不同的 finding。"""
    return one_finding_each(provider)[lane].http


@dataclass(frozen=True)
class Result:
    returncode: int
    stdout: bytes
    stderr: str
    requests: list[tuple[str, str]]  # 依收到順序的（題, lane）


class Review:
    """dump 好的 prompt 目錄與假伺服器。"""

    def __init__(
        self,
        server: FakeProviderServer,
        gohelper: Path,
        home: Path,
        case_ids: tuple[str, ...] = (CASE_ID,),
    ) -> None:
        self.server, self.gohelper, self.home = server, gohelper, home
        self.dump_dir = home / "prompts"
        case_set = write_case_set(home / "case-set", case_ids, CASE_LANES)
        subprocess.run(
            [str(gohelper), "dump", str(self.dump_dir)],
            cwd=case_set,
            env=helper_environment(home, PROVIDER),
            check=True,
        )

    def manifest(self) -> dict[str, Any]:
        return json.loads((self.dump_dir / "manifest.json").read_bytes())

    def serve(self, provider: str, answer: Answer | None) -> Callable[[RecordedRequest], Any]:
        """讓假伺服器回應，回傳由請求分辨（題, lane）的函式。依目前的 prompt 目錄。"""
        case_of = {
            (self.dump_dir / p["file"]).read_bytes().decode(): (case["id"], p["lane"])
            for case in self.manifest()["cases"]
            for p in case["prompts"]
        }

        def identify(request: RecordedRequest) -> tuple[str, str]:
            return case_of[sent_prompt(provider, request)]

        def respond(request: RecordedRequest) -> Reply | Hang:
            case_id, lane = identify(request)
            return success(lane, provider) if answer is None else answer(case_id, lane)

        self.server.respond = respond
        return identify

    def command(self, runs_dir: Path, *options: str, provider: str = PROVIDER) -> list[str]:
        base_url = self.server.url + ("/v1" if provider == "openai" else "")
        command = [sys.executable, "-m", "graph_port", "run"]
        command += ["--dump-dir", str(self.dump_dir), "--runs-dir", str(runs_dir)]
        command += ["--helper", str(self.gohelper), "--base-url", base_url]
        return [*command, *ONE_RUN, *options]

    def run(
        self,
        runs_dir: Path,
        *options: str,
        answer: Answer | None = None,
        provider: str = PROVIDER,
    ) -> Result:
        identify = self.serve(provider, answer)
        before = len(self.server.requests)
        completed = subprocess.run(
            self.command(runs_dir, *options, provider=provider),
            cwd=PROJECT_DIR,
            env=port_environment(self.home),
            capture_output=True,
            timeout=RUN_TIMEOUT,
        )
        stderr = completed.stderr.decode(errors="replace")
        assert FAKE_KEY.encode() not in completed.stdout, "key 出現在 stdout"
        assert FAKE_KEY not in stderr, "key 出現在 stderr"
        return Result(
            completed.returncode,
            completed.stdout,
            stderr,
            [identify(request) for request in self.server.requests[before:]],
        )


def lanes_of(case_id: str) -> list[tuple[str, str]]:
    return [(case_id, lane) for lane in CASE_LANES]


def statuses(result: Result) -> list[tuple[str, str, bool]]:
    completed = subprocess.CompletedProcess([], result.returncode, result.stdout)
    return [(line["case"], line["origin"], line["complete"]) for line in case_lines(completed)]


def without_time(line: dict[str, Any]) -> dict[str, Any]:
    return {key: value for key, value in line.items() if key != "time"}


def saved_so_far(checkpoint_file: Path) -> list[str]:
    """checkpoint 檔裡已有結果的 lane；檔案或資料表還沒建好時是空的。"""
    try:
        return saved_lanes(checkpoint_file)
    except sqlite3.OperationalError:
        return []


def checkpoint_rows(checkpoint_file: Path) -> dict[str, int]:
    """行程結束後檔案裡剩下的列數。"""
    assert checkpoint_file.is_file(), f"沒有 checkpoint 檔 {checkpoint_file.name}"
    with closing(sqlite3.connect(checkpoint_file)) as conn:
        return {
            table: conn.execute(f"SELECT count(*) FROM {table}").fetchone()[0]
            for table in ("checkpoints", "writes")
        }


# S-08


def kill_during_third_lane(review: Review, runs_dir: Path) -> None:
    """第三個請求不回應；前兩個 lane 的結果寫進檔案之後，以 SIGKILL 結束行程。"""
    third_received = threading.Event()

    def answer(case_id: str, lane: str) -> Reply | Hang:
        if lane != GAMMA:
            return success(lane)
        third_received.set()
        return Hang()

    review.serve(PROVIDER, answer)
    checkpoint_file = runs_dir / "checkpoints.sqlite"
    log = review.home / "killed.log"
    with log.open("wb") as output:
        process = subprocess.Popen(
            review.command(runs_dir),
            cwd=PROJECT_DIR,
            env=port_environment(review.home),
            stdout=output,
            stderr=output,
        )
        try:
            deadline = time.monotonic() + HANG_LIMIT_SECONDS
            # 兩個條件都成立時，第三個 lane 正在等回應，前兩個的寫入已經落地。
            while not (
                third_received.is_set() and saved_so_far(checkpoint_file) == [ALPHA, BETA]
            ):
                assert process.poll() is None, (
                    f"行程在被結束前就退出了：{log.read_text(errors='replace')}"
                )
                assert time.monotonic() < deadline, (
                    f"第三個請求{'已' if third_received.is_set() else '未'}收到，"
                    f"檔案裡的 lane 是 {saved_so_far(checkpoint_file)}"
                )
                time.sleep(0.01)
        finally:
            process.kill()
            process.wait()
    assert process.returncode == -signal.SIGKILL, f"exit code 是 {process.returncode}"


def test_killed_run_sends_missing_lanes_only(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    review = Review(fake_server, gohelper, tmp_path)
    runs_dir = tmp_path / "runs"

    kill_during_third_lane(review, runs_dir)
    assert len(fake_server.requests) == 3, "第一次應送出 3 個請求"
    assert graph_lines(runs_dir) == [], "第一次被中斷，不應有結果行"

    second = review.run(runs_dir)
    assert second.requests == [(CASE_ID, GAMMA)], (
        f"第二次應只送沒完成的第三個 lane（1 個請求），實際送了 {second.requests}"
    )
    assert second.returncode == 0, f"第二次的 exit code 應是 0：{second.stderr!r}"
    assert statuses(second) == [(CASE_ID, "sent", True)]

    control_dir = tmp_path / "control-runs"
    control = review.run(control_dir)
    assert control.requests == lanes_of(CASE_ID), "對照組：全新的 --runs-dir 送 3 個請求"
    [resumed], [fresh] = graph_lines(runs_dir), graph_lines(control_dir)
    assert len(fresh["findings"]) == len(CASE_LANES), "對照組應有每個 lane 的 finding"
    assert without_time(resumed) == without_time(fresh), "續跑的結果行應與對照相同"


# S-09：決策表的列


def finished_without_result_line(server: FakeProviderServer, gohelper: Path, home: Path) -> None:
    """「沒有結果行／已結束，每個 lane 都成功」：第一組，從 checkpoint 補寫。"""
    row = "決策表「已結束，每個 lane 都成功」"
    first_case, second_case = "case-1", "case-2"
    review = Review(server, gohelper, home, (first_case, second_case))
    runs_dir = home / "runs"
    runs_dir.mkdir()
    result_file = runs_dir / "graph.jsonl"
    result_file.touch()
    result_file.chmod(0o400)
    assert not os.access(result_file, os.W_OK), "唯讀沒有作用（以 root 執行？）"

    first = review.run(runs_dir)
    assert first.requests == lanes_of(first_case), (
        f"{row}：寫不進結果行就停，第一次只送第 1 題，實際是 {first.requests}"
    )
    assert first.returncode != 0, f"{row}：第一次的 exit code 應非 0"
    assert graph_lines(runs_dir) == []

    result_file.chmod(0o600)
    second = review.run(runs_dir)
    assert second.requests == lanes_of(second_case), (
        f"{row}：缺的結果行應從 checkpoint 補寫（第 1 題 0 個請求），只送第 2 題，"
        f"實際送了 {second.requests}"
    )
    assert statuses(second) == [(first_case, "checkpoint", True), (second_case, "sent", True)]
    lines = graph_lines(runs_dir)
    assert [(line["case"], len(line["findings"])) for line in lines] == [
        (first_case, 3),
        (second_case, 3),
    ], f"{row}：結果檔應有 2 行、每行 3 筆 findings"
    assert [line["input"] for line in lines] == [c["input"] for c in review.manifest()["cases"]]
    printed = [json.loads(out.stdout.splitlines()[0])["findings"] for out in (first, second)]
    assert lines[0]["findings"] == printed[0] == printed[1], f"{row}：補寫的 findings 應是原本的"
    assert second.returncode == 0, f"{row}：第二次的 exit code 應是 0：{second.stderr!r}"


def check_started_over(
    row: str, review: Review, runs_dir: Path, answer: Answer, *first_options: str
) -> None:
    """第一次未完成，第二次以同一個指令、正常的伺服器從頭執行。"""
    first = review.run(runs_dir, *first_options, answer=answer)
    assert first.requests == lanes_of(CASE_ID), f"{row}：第一次應送 3 個請求：{first.stderr!r}"
    assert graph_lines(runs_dir) == [], f"{row}：第一次未完成，不應有結果行"
    assert first.returncode != 0, f"{row}：第一次的 exit code 應非 0"
    # 下一次執行之前先記下，REQ-06 要求當場刪掉。
    left = checkpoint_rows(runs_dir / "checkpoints.sqlite")

    second = review.run(runs_dir)
    assert second.requests == lanes_of(CASE_ID), (
        f"{row}：第二次應從頭送 3 個請求，實際是 {second.requests}"
    )
    assert second.returncode == 0, f"{row}：第二次的 exit code 應是 0：{second.stderr!r}"
    [line] = graph_lines(runs_dir)
    assert len(line["findings"]) == 3, f"{row}：結果行應恰好 3 筆 findings，實際是 {line}"

    assert left == {"checkpoints": 0, "writes": 0}, (
        f"{row}：REQ-06 未完成的審查應當場刪掉 checkpoint，第一次結束後還有 {left}"
    )


def finished_with_failed_lane(server: FakeProviderServer, gohelper: Path, home: Path) -> None:
    """「沒有結果行／已結束，有 lane 失敗」：第二組。"""

    def answer(case_id: str, lane: str) -> Reply:
        return SERVER_ERROR if lane == BETA else success(lane)

    check_started_over(
        "決策表「已結束，有 lane 失敗」", Review(server, gohelper, home), home / "runs", answer
    )


def timed_out(server: FakeProviderServer, gohelper: Path, home: Path) -> None:
    """「沒有結果行／上次逾時，已刪掉」：第三組。"""

    def answer(case_id: str, lane: str) -> Reply | Hang:
        return Hang() if lane == GAMMA else success(lane)

    check_started_over(
        "決策表「上次逾時，已刪掉」",
        Review(server, gohelper, home),
        home / "runs",
        answer,
        "--review-timeout",
        "1",
    )


def changed_setting(server: FakeProviderServer, gohelper: Path, home: Path) -> None:
    """第四組：thread_id 涵蓋的任一項改了，就是沒有 checkpoint，從頭執行。"""
    review = Review(server, gohelper, home)
    runs_dir = home / "runs"
    result_file = runs_dir / "graph.jsonl"
    manifest_file = review.dump_dir / "manifest.json"
    original = manifest_file.read_bytes()
    prompt_file = review.dump_dir / review.manifest()["cases"][0]["prompts"][0]["file"]
    original_prompt = prompt_file.read_bytes()

    completed = review.run(runs_dir)
    assert completed.returncode == 0, f"第四組：先正常完成一次：{completed.stderr!r}"
    assert len(graph_lines(runs_dir)) == 1

    def change_prompt(manifest: dict[str, Any]) -> None:
        changed = original_prompt + b"\nchanged\n"
        prompt_file.write_bytes(changed)
        manifest["cases"][0]["prompts"][0]["sha256"] = hashlib.sha256(changed).hexdigest()

    def change_model(manifest: dict[str, Any]) -> None:
        manifest["model"] += "-changed"

    def change_input(manifest: dict[str, Any]) -> None:
        manifest["cases"][0]["input"] += "-changed"

    def change_max_output_tokens(manifest: dict[str, Any]) -> None:
        manifest["settings"]["max_output_tokens"] += 1

    def change_provider(manifest: dict[str, Any]) -> None:
        manifest["provider"] = "anthropic"

    def change_nothing(manifest: dict[str, Any]) -> None:
        pass

    # (改的是哪一項, 改 manifest 的方法, 額外的選項, 回應用哪個 provider 的格式)
    changes = [
        ("prompt 與 sha256", change_prompt, (), PROVIDER),
        ("model", change_model, (), PROVIDER),
        ("input", change_input, (), PROVIDER),
        ("settings.max_output_tokens", change_max_output_tokens, (), PROVIDER),
        ("provider", change_provider, (), "anthropic"),
        ("--test-graph-version", change_nothing, ("--test-graph-version", "99"), PROVIDER),
    ]
    for name, change, options, provider in changes:
        manifest = json.loads(original)
        change(manifest)
        manifest_file.write_text(json.dumps(manifest), encoding="utf-8")
        result_file.write_bytes(b"")

        again = review.run(runs_dir, *options, provider=provider)

        assert again.requests == lanes_of(CASE_ID), (
            f"第四組只改 {name}：應從頭送 3 個請求，實際是 {again.requests}；{again.stderr!r}"
        )
        assert again.returncode == 0, f"第四組只改 {name}：{again.stderr!r}"
        manifest_file.write_bytes(original)
        prompt_file.write_bytes(original_prompt)

    # 對照：什麼都不改時沿用最初的 checkpoint，上面的 3 個請求才是因為改了那一項。
    result_file.write_bytes(b"")
    unchanged = review.run(runs_dir)
    assert unchanged.requests == [], (
        "決策表「已結束，每個 lane 都成功」：什麼都不改、只清空結果檔時應從 checkpoint 補寫"
        f"（0 個請求），實際送了 {unchanged.requests}"
    )
    assert statuses(unchanged) == [(CASE_ID, "checkpoint", True)]
    assert len(graph_lines(runs_dir)) == 1


@pytest.mark.parametrize(
    "group",
    [
        pytest.param(finished_without_result_line, id="finished-all-ok-line-missing"),
        pytest.param(finished_with_failed_lane, id="finished-with-failed-lane"),
        pytest.param(timed_out, id="timed-out"),
        pytest.param(changed_setting, id="changed-setting"),
    ],
)
def test_finished_review_is_written_or_started_over(
    group: Callable[[FakeProviderServer, Path, Path], None],
    fake_server: FakeProviderServer,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    group(fake_server, gohelper, tmp_path)
