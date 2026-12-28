"""S-07：間隔、停止規則與接著跑（REQ-05）。

一律以子行程執行 python -m graph_port run，對本機的假伺服器。間隔用 --test-clock，
測試不真的等待：程式若真的睡過間隔，子行程的時限會先到。
"""

import json
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest

from conftest import (
    CASE_ID,
    CASE_LANES,
    FakeProviderServer,
    RecordedRequest,
    Reply,
    provider_reply,
    write_case_set,
)
from test_parity import case_lines, helper_environment, port_environment
from test_providers import FAKE_KEY, PROJECT_DIR, sent_prompt

PROVIDER = "openai"
TWO_LANES = CASE_LANES[:2]
ALPHA = CASE_LANES[0]
# A 組預設間隔要等 5 × 13 秒，真的睡就超過這個時限。
RUN_TIMEOUT = 45
# spec 只說「在 stderr 印出最多會送幾個請求」，這個措辭是本測試定的。
CEILING = re.compile(r"at most (\d+) requests?\b")
SERVER_ERROR = Reply(b'{"error": {"message": "fake server error"}}', status=500)


def numbered_cases(count: int) -> tuple[str, ...]:
    return tuple(f"case-{number}" for number in range(1, count + 1))


@dataclass(frozen=True)
class Outcome:
    returncode: int
    stdout: bytes
    stderr: str
    requests: list[tuple[str, str]]  # 依收到順序的（題, lane）
    stderr_at_first_request: str | None


class Port:
    """dump 好的 prompt 目錄與假伺服器。"""

    def __init__(
        self,
        server: FakeProviderServer,
        gohelper: Path,
        home: Path,
        case_ids: tuple[str, ...],
        lanes: tuple[str, ...],
    ) -> None:
        self.server, self.gohelper, self.home = server, gohelper, home
        self.dump_dir = home / "prompts"
        case_set = write_case_set(home / "case-set", case_ids, lanes)
        subprocess.run(
            [str(gohelper), "dump", str(self.dump_dir)],
            cwd=case_set,
            env=helper_environment(home, PROVIDER),
            check=True,
        )
        self.manifest = json.loads((self.dump_dir / "manifest.json").read_bytes())
        self.case_of = {
            (self.dump_dir / p["file"]).read_bytes().decode(): (case["id"], p["lane"])
            for case in self.manifest["cases"]
            for p in case["prompts"]
        }
        # 分不出題與 lane，或兩題的結果行鍵相同，下面的斷言就沒有意義。
        assert len(self.case_of) == len(case_ids) * len(lanes), "有兩份相同的 prompt"
        assert len({case["input"] for case in self.manifest["cases"]}) == len(case_ids)

    def identify(self, request: RecordedRequest) -> tuple[str, str]:
        return self.case_of[sent_prompt(PROVIDER, request)]

    def success(self, lane: str) -> Reply:
        text = "```json\n" + json.dumps({"laneId": lane, "findings": []}) + "\n```"
        return Reply(provider_reply(PROVIDER, text))

    def run(self, runs_dir: Path, *options: str, reply=None) -> Outcome:
        """reply(第幾個請求, 題, lane) 決定回應，不給就一律成功。"""
        before = len(self.server.requests)
        stderr_file = self.home / "stderr.log"
        seen: list[str] = []

        def respond(request: RecordedRequest) -> Reply:
            if len(self.server.requests) == before + 1:
                seen.append(stderr_file.read_text(errors="replace"))
            case_id, lane = self.identify(request)
            if reply is None:
                return self.success(lane)
            return reply(len(self.server.requests) - before, case_id, lane)

        self.server.respond = respond
        command = [sys.executable, "-m", "graph_port", "run"]
        command += ["--dump-dir", str(self.dump_dir), "--runs-dir", str(runs_dir)]
        command += ["--helper", str(self.gohelper), "--base-url", f"{self.server.url}/v1"]
        command += options
        with stderr_file.open("wb") as stderr:
            try:
                result = subprocess.run(
                    command,
                    cwd=PROJECT_DIR,
                    env=port_environment(self.home),
                    stdout=subprocess.PIPE,
                    stderr=stderr,
                    timeout=RUN_TIMEOUT,
                )
            except subprocess.TimeoutExpired:
                pytest.fail(f"{RUN_TIMEOUT} 秒內沒有結束：是不是真的在等間隔", pytrace=False)
        errors = stderr_file.read_text(errors="replace")
        assert FAKE_KEY.encode() not in result.stdout, "key 出現在 stdout"
        assert FAKE_KEY not in errors, "key 出現在 stderr"
        return Outcome(
            result.returncode,
            result.stdout,
            errors,
            [self.identify(request) for request in self.server.requests[before:]],
            seen[0] if seen else None,
        )


def result_lines(file: Path) -> list[dict[str, Any]]:
    if not file.exists():
        return []
    return [json.loads(line) for line in file.read_bytes().splitlines()]


def statuses(outcome: Outcome) -> list[tuple[str, int, str, bool]]:
    completed = subprocess.CompletedProcess([], outcome.returncode, outcome.stdout)
    return [
        (line["case"], line["run"], line["origin"], line["complete"])
        for line in case_lines(completed)
    ]


def check_ceiling(outcome: Outcome, expected: int, group: str) -> None:
    """上限印在 stderr，而且在第一個請求之前就印了。"""
    rule = f"{group}：REQ-05「先印出上限」"
    printed = [int(number) for number in CEILING.findall(outcome.stderr)]
    assert printed == [expected], (
        f"{rule}：預期一則 'at most {expected} requests'，stderr 是 {outcome.stderr!r}"
    )
    if outcome.requests:
        assert CEILING.search(outcome.stderr_at_first_request or ""), (
            f"{rule}：收到第一個請求時 stderr 還沒有上限"
        )


def test_group_a_interval_on_test_clock(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    case_ids = numbered_cases(2)
    port = Port(fake_server, gohelper, tmp_path, case_ids, CASE_LANES)
    clock = tmp_path / "clock"
    clock.write_text("1000", encoding="ascii")
    starts: list[float] = []

    def reply(number: int, case_id: str, lane: str) -> Reply:
        starts.append(float(clock.read_text(encoding="ascii")))
        # 延遲讓同時送出的請求重疊得到。
        return Reply(port.success(lane).body, delay=0.1)

    outcome = port.run(
        tmp_path / "runs", "--runs", "1", "--test-clock", str(clock), reply=reply
    )

    order = [(case_id, lane) for case_id in case_ids for lane in CASE_LANES]
    assert outcome.requests == order, (
        f"A 組：預期 6 個請求，每一題依 lane 的宣告順序；"
        f"exit {outcome.returncode}，stderr {outcome.stderr!r}"
    )
    assert fake_server.max_in_flight == 1, "A 組：REQ-05「一次一個 lane」"
    assert starts[0] == 1000, f"A 組：REQ-05「第一個請求不等」，開始時間 {starts[0]}"
    gaps = [later - earlier for earlier, later in zip(starts, starts[1:])]
    assert all(gap >= 13 for gap in gaps), f"A 組：REQ-05 預設間隔 13 秒，相鄰差 {gaps}"
    assert outcome.returncode == 0, f"A 組：全部完成的 exit code 是 0：{outcome.stderr!r}"
    check_ceiling(outcome, 6, "A 組")


def test_group_b_stop_after_three_incomplete_then_continue(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    case_ids = numbered_cases(5)
    port = Port(fake_server, gohelper, tmp_path, case_ids, TWO_LANES)
    runs_dir = tmp_path / "runs"
    options = ("--runs", "2", "--interval", "0")
    slots = [(case_id, run) for run in (1, 2) for case_id in case_ids]

    def requests_of(chosen: list[tuple[str, int]]) -> list[tuple[str, str]]:
        return [(case_id, lane) for case_id, _ in chosen for lane in TWO_LANES]

    def fail_from_seventh(number: int, case_id: str, lane: str) -> Reply:
        return SERVER_ERROR if number >= 7 else port.success(lane)

    first = port.run(runs_dir, *options, reply=fail_from_seventh)
    assert len(first.requests) == 12, (
        f"B 組第一次：REQ-05「連續 3 次未完成就停」，預期 12 個請求，收到 {len(first.requests)}"
    )
    assert first.requests == requests_of(slots[:6]), "B 組第一次：REQ-05「送出的順序」"
    assert statuses(first) == [
        *((*slot, "sent", True) for slot in slots[:3]),
        *((*slot, "sent", False) for slot in slots[3:6]),
        *((*slot, "not_run", False) for slot in slots[6:]),
    ], "B 組第一次：stdout 每一次一行"
    assert len(result_lines(runs_dir / "graph.jsonl")) == 3, "B 組第一次：結果檔 3 行"
    assert first.returncode != 0, "B 組第一次：exit code 非 0"
    check_ceiling(first, 20, "B 組第一次")

    second = port.run(runs_dir, *options)
    assert len(second.requests) == 14, (
        f"B 組第二次：已有結果行的次要沿用，預期 14 個請求，收到 {len(second.requests)}"
    )
    assert second.requests == requests_of(slots[3:]), "B 組第二次：只送沒有結果行的次，依序"
    assert statuses(second) == [
        *((*slot, "stored", True) for slot in slots[:3]),
        *((*slot, "sent", True) for slot in slots[3:]),
    ], "B 組第二次：stdout 的 origin"
    assert len(result_lines(runs_dir / "graph.jsonl")) == 10, "B 組第二次：結果檔 10 行"
    assert second.returncode == 0, f"B 組第二次：exit code 0：{second.stderr!r}"
    check_ceiling(second, 14, "B 組第二次")

    third = port.run(runs_dir, *options)
    assert third.requests == [], "B 組第三次：全部沿用，沒有請求"
    assert statuses(third) == [(*slot, "stored", True) for slot in slots]
    assert len(result_lines(runs_dir / "graph.jsonl")) == 10, "B 組第三次：沿用不寫結果行"
    assert third.returncode == 0, f"B 組第三次：要求的次都完成：{third.stderr!r}"
    check_ceiling(third, 0, "B 組第三次")


def test_group_c_stored_review_does_not_change_the_count(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    case_ids = numbered_cases(5)
    port = Port(fake_server, gohelper, tmp_path, case_ids, TWO_LANES)
    # 第 2 題的結果行，REQ-08 的鍵：provider、model、mode、input、run。
    stored = {
        "provider": port.manifest["provider"],
        "model": port.manifest["model"],
        "mode": "multi",
        "input": port.manifest["cases"][1]["input"],
        "run": 1,
        "case": case_ids[1],
        "findings": [],
        "structured": True,
        "time": "2026-01-02T03:04:05+00:00",
    }
    runs_dir = tmp_path / "runs"
    runs_dir.mkdir()
    (runs_dir / "graph.jsonl").write_text(json.dumps(stored) + "\n", encoding="ascii")

    outcome = port.run(
        runs_dir, "--runs", "1", "--interval", "0", reply=lambda *_: SERVER_ERROR
    )

    sent = [case_ids[0], case_ids[2], case_ids[3]]
    assert outcome.requests == [(case_id, lane) for case_id in sent for lane in TWO_LANES], (
        "C 組：第 2 題沿用（不送、計數不歸零也不加一），第 1、3、4 題未完成後停止，"
        f"預期 6 個請求；收到 {outcome.requests}"
    )
    assert statuses(outcome) == [
        (case_ids[0], 1, "sent", False),
        (case_ids[1], 1, "stored", True),
        (case_ids[2], 1, "sent", False),
        (case_ids[3], 1, "sent", False),
        (case_ids[4], 1, "not_run", False),
    ], "C 組：stdout 的 origin，第 5 題是 not_run"
    assert result_lines(runs_dir / "graph.jsonl") == [stored], "C 組：結果檔不變"
    assert outcome.returncode != 0, "C 組：有未完成的，exit code 非 0"
    check_ceiling(outcome, 8, "C 組")


def test_group_d_second_attempt_resends_the_same_prompt(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    port = Port(fake_server, gohelper, tmp_path, (CASE_ID,), CASE_LANES)
    runs_dir = tmp_path / "runs"

    def unparsable_first(number: int, case_id: str, lane: str) -> Reply:
        if number == 1:
            return Reply(provider_reply(PROVIDER, "not a lane result"))
        return port.success(lane)

    outcome = port.run(
        runs_dir, "--runs", "1", "--attempts", "2", "--interval", "0", reply=unparsable_first
    )

    assert [lane for _, lane in outcome.requests] == [ALPHA, *CASE_LANES], (
        f"D 組：第一個 lane 重試一次，預期 4 個請求；exit {outcome.returncode}，"
        f"stderr {outcome.stderr!r}"
    )
    first, second = fake_server.requests[:2]
    assert sent_prompt(PROVIDER, first) == sent_prompt(PROVIDER, second), "D 組：重送原本的 prompt"
    assert len(result_lines(runs_dir / "graph-attempts-2.jsonl")) == 1, (
        "D 組：--attempts 2 的結果行寫到 graph-attempts-2.jsonl"
    )
    assert not (runs_dir / "graph.jsonl").exists(), "D 組：不寫進 graph.jsonl"
    assert statuses(outcome) == [(CASE_ID, 1, "sent", True)], "D 組：重試成功算完成"
    assert outcome.returncode == 0, f"D 組：exit code 0：{outcome.stderr!r}"
    check_ceiling(outcome, 6, "D 組")


# (選項, 不合法的值, 對照用的合法值)
INVALID_OPTIONS = [
    pytest.param("--attempts", "4", "3", id="attempts-4"),
    pytest.param("--runs", "0", "1", id="runs-0"),
    pytest.param("--interval", "-1", "0", id="interval-negative"),
    pytest.param("--case", "no-such-case", CASE_ID, id="case-not-in-manifest"),
]


@pytest.mark.parametrize("option, invalid, valid", INVALID_OPTIONS)
def test_invalid_option_sends_nothing(
    option: str,
    invalid: str,
    valid: str,
    fake_server: FakeProviderServer,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    port = Port(fake_server, gohelper, tmp_path, (CASE_ID,), CASE_LANES)
    base = {"--runs": "1", "--interval": "0"}

    def run(name: str, value: str) -> Outcome:
        options = {**base, option: value}
        return port.run(tmp_path / name, *(part for pair in options.items() for part in pair))

    refused = run("invalid", invalid)
    assert refused.returncode != 0, f"{option} {invalid}：REQ-05 要求 exit code 非 0"
    assert refused.requests == [], f"{option} {invalid}：不合法的選項不送請求"

    # 對照：合法的值會送出請求，上面的拒絕才是因為那個值，不是因為沒有這個選項。
    accepted = run("valid", valid)
    assert accepted.returncode == 0 and len(accepted.requests) == len(CASE_LANES), (
        f"{option} {valid}：合法的值應該執行；exit {accepted.returncode}，"
        f"stderr {accepted.stderr!r}"
    )
