"""S-11：結果行與用量（REQ-08）。

以子行程執行 python -m graph_port run，對本機的假伺服器；耗時用 --test-clock 模擬。
"""

import hashlib
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from datetime import datetime, timedelta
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
)
from test_parity import CHANGED_FILE, case_lines, dumped_port, helper_environment, port_environment
from test_providers import FAKE_KEY, PROJECT_DIR, sent_prompt

ALPHA, BETA, GAMMA = CASE_LANES
RUN_TIMEOUT = 45
CLOCK_START = 1000
# 模型寫的文字與伺服器的錯誤文字；兩個檔都不能出現。
TITLE = "UNSTORABLE-TITLE"
RATIONALE = "UNSTORABLE-RATIONALE"
ERROR_TEXT = "UNSTORABLE-ERROR"
# 缺欄位、沒有換行結尾的結果行。
PARTIAL_LINE = b'{"provider": "openai", "case": "SEEDED-PARTIAL-LINE"}'

RESULT_FIELDS = {
    "provider", "model", "mode", "input", "run", "case", "findings", "structured", "time",
}  # fmt: skip
USAGE_FIELDS = {
    "manifest", "graph", "thread_id", "case", "run", "node", "lane", "attempt", "outcome",
    "duration_ms", "input_tokens", "output_tokens", "time",
}  # fmt: skip


def usage_reply(provider: str, text: str, tokens: tuple[int, int] | None) -> bytes:
    """成功的回應本文，用量換成 (輸入, 輸出)；None 是回應沒有用量。"""
    body = json.loads(provider_reply(provider, text))
    key = "usageMetadata" if provider == "gemini" else "usage"
    del body[key]
    if tokens is not None:
        sent, received = tokens
        if provider == "gemini":
            # 輸出是候選與思考的和（internal/ai/gemini.go）。
            body[key] = {
                "promptTokenCount": sent,
                "candidatesTokenCount": received - 2,
                "thoughtsTokenCount": 2,
            }
        else:
            body[key] = {"input_tokens": sent, "output_tokens": received}
    return json.dumps(body).encode()


def lane_text(lane: str) -> str:
    """一筆 finding，每個 lane 在不同的行。"""
    finding = {
        "title": f"{TITLE} {lane}",
        "severity": "low",
        "rationale": f"{RATIONALE} {lane}",
        "file": CHANGED_FILE,
        "category": "correctness",
        "line": 10 * (CASE_LANES.index(lane) + 1),
    }
    return "```json\n" + json.dumps({"laneId": lane, "findings": [finding]}) + "\n```"


def usage_totals(
    calls: int,
    sent: int,
    received: int,
    without_usage: int,
    generate: tuple[int, int, int] = (0, 0, 0),
    parse: tuple[int, int, int] = (0, 0, 0),
) -> dict[str, Any]:
    """REQ-08 規定的最後一行。"""
    names = ("calls", "input_tokens", "output_tokens")
    return {
        "usage_totals": {
            "calls": calls,
            "input_tokens": sent,
            "output_tokens": received,
            "calls_without_usage": without_usage,
            "generate": dict(zip(names, generate)),
            "parse": dict(zip(names, parse)),
        }
    }


@dataclass(frozen=True)
class Outcome:
    returncode: int
    stdout: bytes
    stderr: str
    lanes: list[str]  # 依收到請求的順序


@dataclass(frozen=True)
class Harness:
    server: FakeProviderServer
    gohelper: Path
    dump_dir: Path
    provider: str
    home: Path
    clock: Path

    def run(
        self,
        runs_dir: Path,
        replies: dict[str, Reply],
        runs: int = 1,
        seconds: dict[str, int] | None = None,
    ) -> Outcome:
        """seconds 是各 lane 回應前要加進時鐘檔的秒數。"""
        manifest = json.loads((self.dump_dir / "manifest.json").read_bytes())
        lane_of = {
            (self.dump_dir / p["file"]).read_bytes().decode(): p["lane"]
            for p in manifest["cases"][0]["prompts"]
        }

        def lane_for(request: RecordedRequest) -> str:
            return lane_of[sent_prompt(self.provider, request)]

        def respond(request: RecordedRequest) -> Reply:
            lane = lane_for(request)
            if passed := (seconds or {}).get(lane):
                now = float(self.clock.read_text(encoding="ascii"))
                self.clock.write_text(repr(now + passed), encoding="ascii")
            return replies[lane]

        self.server.respond = respond
        before = len(self.server.requests)
        base_url = self.server.url + ("/v1" if self.provider == "openai" else "")
        command = [sys.executable, "-m", "graph_port", "run"]
        command += ["--dump-dir", str(self.dump_dir), "--runs-dir", str(runs_dir)]
        command += ["--helper", str(self.gohelper), "--base-url", base_url]
        # 間隔用預設的 13 秒，時間都由時鐘檔決定。
        command += ["--runs", str(runs), "--test-clock", str(self.clock)]
        result = subprocess.run(
            command,
            cwd=PROJECT_DIR,
            env=port_environment(self.home),
            capture_output=True,
            timeout=RUN_TIMEOUT,
        )
        return Outcome(
            result.returncode,
            result.stdout,
            result.stderr.decode(errors="replace"),
            [lane_for(request) for request in self.server.requests[before:]],
        )


def json_lines(data: bytes) -> list[dict[str, Any]]:
    return [json.loads(line) for line in data.splitlines()]


def check_new_usage(
    runs_dir: Path, before: bytes, common: dict[str, Any], expected: list[tuple]
) -> list[dict[str, Any]]:
    """usage.jsonl 保留原內容並多出 expected 的行。

    expected 每一項是 (node, lane, attempt, outcome, duration_ms, input_tokens, output_tokens)。
    """
    data = (runs_dir / "usage.jsonl").read_bytes()
    assert data.startswith(before), "usage.jsonl 原有的內容變了"
    added = json_lines(data[len(before) :])
    assert len(added) == len(expected), (
        f"REQ-08：每次模型呼叫與每次合併節點各一行，usage.jsonl 應多 {len(expected)} 行，"
        f"實際多 {len(added)} 行"
    )
    names = ("node", "lane", "attempt", "outcome", "duration_ms", "input_tokens", "output_tokens")
    for line, values in zip(added, expected):
        assert set(line) == USAGE_FIELDS, sorted(line)
        assert {name: line[name] for name in names} == dict(zip(names, values))
        assert {name: line[name] for name in common} == common
        assert re.fullmatch(rf"port:{CASE_ID}:{line['run']}:[0-9a-f]{{16}}", line["thread_id"])
        assert datetime.fromisoformat(line["time"]).utcoffset() == timedelta(0), line["time"]
    return added


def check_last_line(outcome: Outcome, expected: dict[str, Any]) -> None:
    assert outcome.stdout.isascii()
    lines = outcome.stdout.splitlines()
    assert lines and json.loads(lines[-1]) == expected, (
        f"REQ-08：stdout 最後一行是用量總計 {expected}，實際是 {lines[-1:]}"
    )


def check_no_model_text(runs_dir: Path) -> None:
    """兩個檔都不含模型寫的文字、prompt、錯誤文字與 key。"""
    for name in ("graph.jsonl", "usage.jsonl"):
        file = runs_dir / name
        data = file.read_bytes() if file.exists() else b""
        for text in (TITLE, RATIONALE, ERROR_TEXT, FAKE_KEY, f"{ALPHA} lane."):
            assert text.encode() not in data, f"{name} 含有 {text!r}"


@pytest.mark.parametrize("provider", ("openai", "anthropic", "gemini"))
def test_result_line_and_usage(
    provider: str,
    fake_server: FakeProviderServer,
    case_set: Path,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    port = dumped_port(fake_server, gohelper, case_set, tmp_path, provider)
    clock = tmp_path / "clock"
    clock.write_text(str(CLOCK_START), encoding="ascii")
    harness = Harness(fake_server, gohelper, port.dump_dir, provider, tmp_path, clock)

    manifest_bytes = (port.dump_dir / "manifest.json").read_bytes()
    manifest = json.loads(manifest_bytes)
    digest = hashlib.sha256(manifest_bytes).hexdigest()
    common = {"manifest": digest, "graph": "port", "case": CASE_ID, "run": 1}

    # GIVEN：一行缺欄位而且沒有換行的結果行；另一個 manifest 與 extended 的用量行。
    runs_dir = tmp_path / "runs"
    runs_dir.mkdir()
    graph_file, usage_file = runs_dir / "graph.jsonl", runs_dir / "usage.jsonl"
    graph_file.write_bytes(PARTIAL_LINE)
    seeded = {
        **common,
        "thread_id": f"port:{CASE_ID}:1:0000000000000000",
        "node": "lane",
        "lane": ALPHA,
        "attempt": 1,
        "duration_ms": 1,
        "time": "2026-01-02T03:04:05+00:00",
    }
    other_manifest = {**seeded, "manifest": "0" * 64}
    extended = {**seeded, "graph": "extended", "thread_id": f"extended:{CASE_ID}:1:0000000000000000"}
    usage_file.write_text(
        "".join(
            json.dumps({**line, "outcome": outcome, "input_tokens": sent, "output_tokens": got})
            + "\n"
            for line, outcome, sent, got in (
                (other_manifest, "ok", 7000, 700),
                (other_manifest, "parse", 7001, 701),
                (extended, "ok", 9000, 900),
                (extended, "generate", None, None),
            )
        ),
        encoding="ascii",
    )
    usage_before = usage_file.read_bytes()

    # 第一次：alpha 成功、耗時 2 秒；beta 成功但沒有用量；gamma 解析不了。
    first = harness.run(
        runs_dir,
        {
            ALPHA: Reply(usage_reply(provider, lane_text(ALPHA), (100, 20))),
            BETA: Reply(usage_reply(provider, lane_text(BETA), None)),
            GAMMA: Reply(usage_reply(provider, f"{TITLE} is not a lane result", (50, 5))),
        },
        seconds={ALPHA: 2},
    )
    assert first.lanes == list(CASE_LANES), first.stderr
    assert first.returncode == 1, first.stderr
    assert graph_file.read_bytes() == PARTIAL_LINE, "未完成的審查改了 graph.jsonl"
    check_new_usage(
        runs_dir,
        usage_before,
        common,
        [
            ("lane", ALPHA, 1, "ok", 2000, 100, 20),
            # 時鐘在 beta、gamma 之前都因為間隔而前進，不算進 duration_ms。
            ("lane", BETA, 1, "ok", 0, None, None),
            ("lane", GAMMA, 1, "parse", 0, 50, 5),
            ("merge", None, None, "ok", 0, None, None),
        ],
    )
    check_last_line(first, usage_totals(2, 100, 20, 1, parse=(1, 50, 5)))
    [case_line] = case_lines(first)
    assert case_line["complete"] is False
    check_no_model_text(runs_dir)

    # 第二次：三個 lane 都成功。
    tokens = {ALPHA: (200, 30), BETA: (300, 40), GAMMA: (400, 50)}
    all_ok = {
        lane: Reply(usage_reply(provider, lane_text(lane), used)) for lane, used in tokens.items()
    }
    usage_before = usage_file.read_bytes()
    second = harness.run(runs_dir, all_ok)
    assert second.lanes == list(CASE_LANES), second.stderr
    assert second.returncode == 0, second.stderr

    graph_data = graph_file.read_bytes()
    assert graph_data.startswith(PARTIAL_LINE + b"\n"), "新的一行接在沒有換行的舊內容後面"
    assert graph_data.endswith(b"\n")
    [written] = json_lines(graph_data[len(PARTIAL_LINE) + 1 :])
    assert set(written) == RESULT_FIELDS, sorted(written)
    assert datetime.fromisoformat(written["time"]).utcoffset() == timedelta(0), written["time"]
    [case_line] = case_lines(second)
    assert len(written["findings"]) == len(CASE_LANES)
    assert {name: value for name, value in written.items() if name != "time"} == {
        "provider": provider,
        "model": manifest["model"],
        "mode": "multi",
        "input": manifest["cases"][0]["input"],
        "run": 1,
        "case": CASE_ID,
        "findings": case_line["findings"],
        "structured": True,
    }
    assert re.search(r"graph\.jsonl\b.*\bline 1\b", second.stderr), (
        f"REQ-08：讀不懂的行要警告行號：{second.stderr!r}"
    )
    assert "SEEDED-PARTIAL-LINE" not in second.stderr, "警告印出了行的內容"

    check_new_usage(
        runs_dir,
        usage_before,
        common,
        [
            *(("lane", lane, 1, "ok", 0, *tokens[lane]) for lane in CASE_LANES),
            ("merge", None, None, "ok", 0, None, None),
        ],
    )
    # 包含第一次的行，不包含另一個 manifest 與 extended 的行。
    check_last_line(second, usage_totals(5, 1000, 140, 1, parse=(1, 50, 5)))
    check_no_model_text(runs_dir)

    # REQ-08（S-11 之外）：請求失敗的呼叫也寫一行，token 是 null，總計另列。
    failed_dir = tmp_path / "failed-runs"
    body = json.dumps({"error": {"message": ERROR_TEXT}}).encode()
    failed = harness.run(failed_dir, {**all_ok, BETA: Reply(body, status=500)})
    assert failed.lanes == list(CASE_LANES), failed.stderr
    check_new_usage(
        failed_dir,
        b"",
        common,
        [
            ("lane", ALPHA, 1, "ok", 0, 200, 30),
            ("lane", BETA, 1, "generate", 0, None, None),
            ("lane", GAMMA, 1, "ok", 0, 400, 50),
            ("merge", None, None, "ok", 0, None, None),
        ],
    )
    check_last_line(failed, usage_totals(2, 600, 80, 0, generate=(1, 0, 0)))
    check_no_model_text(failed_dir)

    # 推論（spec 的 S-11 沒有要求）：Go 讀得懂移植圖寫的結果檔。score 要每題 3 次才完整。
    rest = harness.run(runs_dir, all_ok, runs=3)
    assert rest.returncode == 0 and len(rest.lanes) == 2 * len(CASE_LANES), rest.stderr
    stored = graph_file.read_bytes()
    report = tmp_path / "report.md"
    score = subprocess.run(
        [str(gohelper), "score", str(graph_file), str(report)],
        cwd=case_set,
        env=helper_environment(tmp_path, provider),
        capture_output=True,
        timeout=60,
    )
    assert score.returncode == 0, score.stderr.decode(errors="replace")
    assert report.is_file()
    assert graph_file.read_bytes() == stored
