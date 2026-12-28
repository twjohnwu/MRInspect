"""S-10：延伸圖（REQ-07）。有 high 就停下來印清單，由人在另一個行程以 resume 確認。

一律以子行程執行 python -m graph_port，對本機的假伺服器。resume 的子行程沒有 key，
proxy 指向只數連線的伺服器。
"""

import json
import os
import shutil
import sqlite3
import subprocess
import sys
from contextlib import closing
from datetime import datetime
from pathlib import Path
from typing import Any

from conftest import CASE_LANES, CountingProxy, FakeProviderServer, Reply
from test_checkpoint import SERVER_ERROR, Result, Review, lanes_of
from test_parity import (
    CHANGED_FILE,
    case_lines,
    finding,
    graph_lines,
    helper_environment,
    lane_text,
    plain,
)
from test_providers import PROJECT_DIR

PROVIDER = "openai"
ALPHA, BETA, GAMMA = CASE_LANES
# 甲、乙、丙。
LOW, HIGH, FAIL = "case-low", "case-high", "case-fail"

# 每個欄位印出的字元上限（REQ-07）。
FIELD_LIMIT = 500
# 終端機控制碼（含 DEL）加上 600 個非 ASCII 的字。
LONG_TITLE = "\x1b[31m\x07\r\x7f" + "長" * 600
CONTROL_RATIONALE = "理由\x1b]0;x\x07\x7f\u009b2J"

# 行距超過 3，合併不會把它們併在一起。
FINDINGS: dict[str, dict[str, list[dict[str, Any]]]] = {
    LOW: {
        ALPHA: [finding("low case medium", "medium", line=10)],
        BETA: [finding("low case first low", "low", line=40)],
        GAMMA: [finding("low case second low", "low", line=70)],
    },
    HIGH: {
        ALPHA: [
            finding(LONG_TITLE, "high", line=10, rationale=CONTROL_RATIONALE),
            finding("high case medium", "medium", line=40),
        ],
        BETA: [finding("second high", "high", line=70)],
        GAMMA: [finding("third high", "high", line=100)],
    },
    FAIL: {
        ALPHA: [finding("fail case high", "high", line=10)],
        BETA: [finding("fail case medium", "medium", line=40)],
        GAMMA: [],  # 回 HTTP 500
    },
}

LINE_FIELDS = {"case", "run", "complete", "origin", "failed_lanes", "findings"}
RESULT_FIELDS = {"thread_id", "case", "run", "confirmed", "unconfirmed"}
EXTENDED_FIELDS = {"thread_id", "provider", "model", "input", "case", "run", "findings", "time"}
HIGH_FIELDS = {"id", "file", "line", "title", "rationale", "truncated"}


def answer(case_id: str, lane: str) -> Reply:
    if (case_id, lane) == (FAIL, GAMMA):
        return SERVER_ERROR
    return plain(PROVIDER, lane_text(lane, *FINDINGS[case_id][lane])).http


def go_merged(gohelper: Path, home: Path, case_id: str) -> dict[str, Any]:
    """同樣的回應直接交給 gohelper parse 與 merge，作為預期值。"""

    def call(command: str, request: dict[str, Any]) -> dict[str, Any]:
        completed = subprocess.run(
            [str(gohelper), command],
            input=json.dumps(request).encode("ascii"),
            env=helper_environment(home, PROVIDER),
            capture_output=True,
            check=True,
            timeout=30,
        )
        return json.loads(completed.stdout)

    results = []
    for lane in CASE_LANES:
        reply = lane_text(lane, *FINDINGS[case_id][lane])
        parsed = call("parse", {"lane": lane, "reply": reply})
        assert parsed["ok"], f"測試資料：{case_id} 的 {lane} 解析不了：{parsed}"
        results.append({"lane": lane, "findings": parsed["findings"]})
    return call("merge", {"lane_order": list(CASE_LANES), "results": results})


def extended_lines(runs_dir: Path) -> list[dict[str, Any]]:
    file = runs_dir / "extended.jsonl"
    if not file.exists():
        return []
    return [json.loads(line) for line in file.read_bytes().splitlines()]


def checkpoint_content(runs_dir: Path) -> dict[str, list[tuple]]:
    """checkpoint 檔裡的每一列。"""
    queries = {
        "checkpoints": "SELECT * FROM checkpoints ORDER BY thread_id, checkpoint_ns, checkpoint_id",
        "writes": "SELECT * FROM writes "
        "ORDER BY thread_id, checkpoint_ns, checkpoint_id, task_id, idx",
    }
    with closing(sqlite3.connect(runs_dir / "checkpoints.sqlite")) as conn:
        return {table: conn.execute(query).fetchall() for table, query in queries.items()}


def run_extended(review: Review, runs_dir: Path, case_id: str) -> Result:
    return review.run(runs_dir, "--graph", "extended", "--case", case_id, answer=answer)


def resume(
    home: Path, proxy: CountingProxy, runs_dir: Path, *arguments: str
) -> subprocess.CompletedProcess[bytes]:
    """另一個行程；沒有 AI_PROVIDER_KEY，任何對外的連線都停在計數伺服器。"""
    command = [sys.executable, "-m", "graph_port", "resume", "--runs-dir", str(runs_dir)]
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "TMPDIR": str(home),
        "HTTP_PROXY": proxy.url,
        "HTTPS_PROXY": proxy.url,
    }
    return subprocess.run(
        [*command, *arguments], cwd=PROJECT_DIR, env=env, capture_output=True, timeout=60
    )


def check_printable(step: str, stdout: bytes) -> None:
    bad = sorted({byte for byte in stdout if not (0x20 <= byte < 0x7F or byte == 0x0A)})
    assert not bad, f"{step}：stdout 有控制字元或非 ASCII 的位元組 {bad}"


def check_waiting_line(step: str, result: Result, origin: str, merged: dict[str, Any]) -> dict:
    """停在中斷點的那一行；回傳 waiting。"""
    assert result.returncode == 3, (
        f"{step}：停在中斷點的 exit code 應是 3，實際 {result.returncode}：{result.stderr!r}"
    )
    check_printable(step, result.stdout)
    completed = subprocess.CompletedProcess([], result.returncode, result.stdout)
    [line] = case_lines(completed)
    assert set(line) == LINE_FIELDS | {"waiting"}, f"{step}：stdout 那一行的欄位是 {sorted(line)}"
    assert (line["case"], line["run"], line["origin"]) == (HIGH, 1, origin), f"{step}：{line}"
    assert line["complete"] is True and line["failed_lanes"] == [], f"{step}：{line}"
    assert line["findings"] == merged["findings"], f"{step}：findings 應是合併結果"
    waiting = line["waiting"]
    assert set(waiting) == {"thread_id", "high"}, f"{step}：waiting 的欄位是 {sorted(waiting)}"
    assert isinstance(waiting["thread_id"], str) and waiting["thread_id"], f"{step}：沒有 thread_id"

    high = [item for item in merged["merged"] if item["severity"] == "high"]
    assert len(waiting["high"]) == len(high) == 3, f"{step}：清單應恰好 3 筆 high：{waiting}"
    for position, (shown, full) in enumerate(zip(waiting["high"], high, strict=True)):
        assert set(shown) == HIGH_FIELDS, f"{step}：清單每筆的欄位是 {sorted(shown)}"
        assert shown["id"] == position, f"{step}：id 應是在合併結果裡的位置：{shown['id']}"
        assert (shown["file"], shown["line"]) == (CHANGED_FILE, full["line"]), f"{step}：{shown}"
        long = [name for name in ("title", "rationale") if len(full[name]) > FIELD_LIMIT]
        assert shown["truncated"] == long, f"{step}：第 {position} 筆的 truncated 應是 {long}"
        for name in ("title", "rationale"):
            assert shown[name] == full[name][:FIELD_LIMIT], (
                f"{step}：第 {position} 筆的 {name} 應是全文的前 {FIELD_LIMIT} 個字元"
            )
    return waiting


def check_refused(
    step: str, completed: subprocess.CompletedProcess[bytes], runs_dir: Path, before: tuple
) -> None:
    assert completed.returncode != 0, f"{step}：應拒絕，exit code 卻是 0：{completed.stdout!r}"
    assert completed.stdout == b"", f"{step}：拒絕時 stdout 應是空的：{completed.stdout!r}"
    assert completed.stderr.strip(), f"{step}：拒絕的原因應寫到 stderr"
    assert checkpoint_content(runs_dir) == before[0], f"{step}：被拒絕後 checkpoint 不應改變"
    assert extended_lines(runs_dir) == before[1], f"{step}：被拒絕後 extended.jsonl 不應改變"


def check_confirmed(
    step: str,
    completed: subprocess.CompletedProcess[bytes],
    thread: str,
    confirmed: list[int],
    unconfirmed: list[int],
) -> None:
    stderr = completed.stderr.decode(errors="replace")
    assert completed.returncode == 0, f"{step}：exit code 應是 0：{stderr!r}"
    check_printable(step, completed.stdout)
    lines = completed.stdout.splitlines()
    assert len(lines) == 1, f"{step}：stdout 應恰好一行：{completed.stdout!r}"
    result = json.loads(lines[0])
    # 欄位恰好這五個，所以沒有模型寫的文字。
    assert set(result) == RESULT_FIELDS, f"{step}：欄位是 {sorted(result)}"
    assert (result["thread_id"], result["case"], result["run"]) == (thread, HIGH, 1), f"{step}"
    assert sorted(result["confirmed"]) == confirmed, f"{step}：confirmed 是 {result}"
    assert sorted(result["unconfirmed"]) == unconfirmed, f"{step}：unconfirmed 是 {result}"


def check_extended_line(
    step: str,
    line: dict[str, Any],
    case_id: str,
    manifest: dict[str, Any],
    merged: dict[str, Any],
    statuses: list[str | None],
) -> None:
    assert set(line) == EXTENDED_FIELDS, f"{step}：{case_id} 那一行的欄位是 {sorted(line)}"
    [case] = [c for c in manifest["cases"] if c["id"] == case_id]
    assert (line["provider"], line["model"], line["input"], line["case"], line["run"]) == (
        manifest["provider"],
        manifest["model"],
        case["input"],
        case_id,
        1,
    ), f"{step}：{line}"
    assert datetime.fromisoformat(line["time"]).tzinfo is not None, f"{step}：time 沒有時區"
    findings = line["findings"]
    assert [f["id"] for f in findings] == list(range(len(merged["merged"]))), f"{step}：id 不對"
    assert [f["status"] for f in findings] == statuses, f"{step}：{case_id} 的 status 不對"
    rest = [{k: v for k, v in f.items() if k not in ("id", "status")} for f in findings]
    assert rest == merged["merged"], (
        f"{step}：{case_id} 的 findings 應全部保留，欄位與全文同 lane.Merge 的結果"
    )


def test_human_confirms_high_findings(
    fake_server: FakeProviderServer,
    counting_proxy: CountingProxy,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    review = Review(fake_server, gohelper, tmp_path, (LOW, HIGH, FAIL))
    manifest = review.manifest()
    runs_dir = tmp_path / "runs"
    merged_low = go_merged(gohelper, tmp_path, LOW)
    merged_high = go_merged(gohelper, tmp_path, HIGH)
    severities = [f["severity"] for f in merged_high["merged"]]
    assert severities == ["high", "high", "high", "medium"], f"測試資料：{severities}"
    full_title = merged_high["merged"][0]["title"]
    assert len(full_title) > 600 and "\x1b" in full_title, "測試資料：長標題要有控制碼"

    step = "步驟 1（甲只有 medium 與 low）"
    low = run_extended(review, runs_dir, LOW)
    assert low.returncode == 0, f"{step}：exit code 應是 0，實際 {low.returncode}：{low.stderr!r}"
    assert low.requests == lanes_of(LOW), f"{step}：應送 3 個請求：{low.requests}"
    [low_line] = case_lines(subprocess.CompletedProcess([], 0, low.stdout))
    assert set(low_line) == LINE_FIELDS, f"{step}：沒有中斷，不應有 waiting：{sorted(low_line)}"
    assert len(extended_lines(runs_dir)) == 1, f"{step}：跑完應寫一行 extended.jsonl"

    step = "步驟 2（乙有 high）"
    high = run_extended(review, runs_dir, HIGH)
    assert high.requests == lanes_of(HIGH), f"{step}：應送 3 個請求：{high.requests}"
    waiting = check_waiting_line(step, high, "sent", merged_high)
    thread = waiting["thread_id"]
    assert len(extended_lines(runs_dir)) == 1, f"{step}：停在中斷點不應寫 extended.jsonl"

    step = "步驟 3（丙有一個 lane 失敗）"
    failed = run_extended(review, runs_dir, FAIL)
    assert failed.returncode == 1, f"{step}：未完成的 exit code 應是 1：{failed.returncode}"
    assert failed.requests == lanes_of(FAIL), f"{step}：應送 3 個請求：{failed.requests}"
    [fail_line] = case_lines(subprocess.CompletedProcess([], 1, failed.stdout))
    assert set(fail_line) == LINE_FIELDS, f"{step}：不應印出清單：{sorted(fail_line)}"
    assert fail_line["complete"] is False, f"{step}：{fail_line}"
    assert fail_line["failed_lanes"] == [{"lane": GAMMA, "kind": "generate"}], f"{step}"
    assert len(extended_lines(runs_dir)) == 1, f"{step}：未完成不應存檔"

    step = "步驟 4（乙重新執行）"
    again = run_extended(review, runs_dir, HIGH)
    assert again.requests == [], f"{step}：不應有新的請求：{again.requests}"
    reprinted = check_waiting_line(step, again, "checkpoint", merged_high)
    assert reprinted == waiting, f"{step}：應印出相同的清單"

    # 之後的 resume 都不應有任何請求或連線。
    requests_before = len(fake_server.requests)

    def refused(step: str, *arguments: str) -> None:
        before = (checkpoint_content(runs_dir), extended_lines(runs_dir))
        completed = resume(tmp_path, counting_proxy, runs_dir, *arguments)
        check_refused(step, completed, runs_dir, before)

    assert checkpoint_content(runs_dir)["checkpoints"], "停在中斷點的乙應有 checkpoint"
    low_thread = extended_lines(runs_dir)[0]["thread_id"]
    refused("resume 1（不存在的 thread_id）", "no-such-thread", "--confirm", "1")
    refused("resume 2（--confirm 99）", thread, "--confirm", "99")
    refused("resume：medium 的 id 不在清單裡", thread, "--confirm", "3")
    refused("resume：清單內外的 id 混在一起", thread, "--confirm", "1,99")
    refused("resume：省略 --confirm", thread)
    refused("resume：沒有停在中斷點（甲已跑完）", low_thread, "--confirm", "")

    # 空字串要用另一份中斷點，在副本上試。
    none_dir = tmp_path / "runs-confirm-none"
    shutil.copytree(runs_dir, none_dir)

    step = "resume 3（確認第二筆 high）"
    completed = resume(tmp_path, counting_proxy, runs_dir, thread, "--confirm", "1")
    check_confirmed(step, completed, thread, [1], [0, 2])
    refused("resume 4（同一筆再確認一次）", thread, "--confirm", "1")

    step = "resume：--confirm 是空字串"
    completed = resume(tmp_path, counting_proxy, none_dir, thread, "--confirm", "")
    check_confirmed(step, completed, thread, [], [0, 1, 2])
    check_extended_line(
        step,
        extended_lines(none_dir)[-1],
        HIGH,
        manifest,
        merged_high,
        ["unconfirmed", "unconfirmed", "unconfirmed", None],
    )

    connections = counting_proxy.connections()
    assert connections == 0, f"resume 不應連任何伺服器，計數伺服器收到 {connections} 個連線"
    assert len(fake_server.requests) == requests_before, "resume 不應送出模型請求"

    step = "步驟 5（結果檔）"
    lines = extended_lines(runs_dir)
    assert [line["case"] for line in lines] == [LOW, HIGH], f"{step}：應有甲與乙 2 行：{lines}"
    check_extended_line(step, lines[0], LOW, manifest, merged_low, [None, None, None])
    check_extended_line(
        step,
        lines[1],
        HIGH,
        manifest,
        merged_high,
        ["unconfirmed", "confirmed", "unconfirmed", None],
    )
    assert lines[1]["thread_id"] == thread, f"{step}：thread_id 應是清單上的那一個"
    assert not graph_lines(runs_dir) and not (runs_dir / "graph.jsonl").exists(), (
        f"{step}：延伸圖不應寫 graph.jsonl"
    )

    step = "步驟 6（確認後再執行乙）"
    stored = run_extended(review, runs_dir, HIGH)
    assert stored.returncode == 0, f"{step}：exit code 應是 0：{stored.stderr!r}"
    assert stored.requests == [], f"{step}：已有那一行，不應送請求：{stored.requests}"
    assert extended_lines(runs_dir) == lines, f"{step}：已有那一行，應沿用"
