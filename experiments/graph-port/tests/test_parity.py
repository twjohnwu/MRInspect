"""S-05：同樣的 lane 回應，移植圖與 Go 版得到同樣的結果。

每一組回應各給兩邊一次：移植圖經假伺服器收 HTTP 回應（python -m graph_port run），
Go 版經 gohelper replay 收 S-04 規則下對應的文字或 .error。
"""

import json
import os
import subprocess
from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any

import pytest

from conftest import CASE_ID, CASE_LANES, FakeProviderServer, RecordedRequest, Reply, provider_reply
from test_providers import FAKE_KEY, run_graph_port, sent_prompt

CHANGED_FILE = "testdata/quality-fixture/alpha.go"
# 控制字元加上超過 512 位元組：拿掉控制字元後，切點落在多位元組字元中間。
LONG_PATH = "src/a\x07b/" + "長" * 200 + ".go"
CUT_PATH = "src/ab/" + "長" * 168


@dataclass(frozen=True)
class LaneReply:
    """一個 lane 的回應：給假伺服器的 HTTP 回應，與給 replay 的檔案。"""

    http: Reply
    text: str
    suffix: str = ".txt"  # ".error" 表示 provider 回傳錯誤


@dataclass(frozen=True)
class ReplySet:
    """S-05 的一組回應。failed 是預期失敗的（lane, 種類）；None 表示完成。"""

    provider: str
    replies: dict[str, LaneReply]
    check_go: Callable[[list[dict]], None]  # 確認這一組在 Go 版真的試到它要試的事
    failed: tuple[str, str] | None = None


def finding(title: str, severity: str = "low", **fields: Any) -> dict[str, Any]:
    base = {"title": title, "severity": severity, "rationale": f"why {title}"}
    return {**base, "file": CHANGED_FILE, "category": "correctness", **fields}


def lane_text(lane_id: str, *findings: dict[str, Any]) -> str:
    # 不做 ASCII 跳脫：單獨的 surrogate 要原樣留在文字裡。
    body = json.dumps({"laneId": lane_id, "findings": list(findings)}, ensure_ascii=False)
    return f"```json\n{body}\n```"


def plain(provider: str, text: str) -> LaneReply:
    return LaneReply(Reply(provider_reply(provider, text)), text)


def one_finding_each(provider: str) -> dict[str, LaneReply]:
    """每個 lane 各一筆不同行的 finding。"""
    return {
        lane: plain(provider, lane_text(lane, finding(f"{lane} issue", line=10 * (index + 1))))
        for index, lane in enumerate(CASE_LANES)
    }


def merged_duplicates() -> ReplySet:
    alpha, beta, gamma = CASE_LANES
    texts = {
        alpha: lane_text(alpha, finding("same a", "low", line=11), finding("no line", "medium")),
        beta: lane_text(beta, finding("same b", "high", line=13)),
        gamma: lane_text(
            gamma,
            finding("same c", "medium", line=14),
            finding("long path", "low", file=LONG_PATH, line=40),
        ),
    }

    def check_go(findings: list[dict]) -> None:
        # 行 11、13、14 併成一筆；沒有行號的與長路徑的各自保留。
        assert len(findings) == 3, findings
        assert [f["severity"] for f in findings if f["line"] == 11] == ["high"], findings
        assert [f["line"] for f in findings].count(None) == 1, findings
        assert CUT_PATH in [f["file"] for f in findings], findings

    return ReplySet("openai", {k: plain("openai", v) for k, v in texts.items()}, check_go)


def no_findings() -> ReplySet:
    replies = {lane: plain("openai", lane_text(lane)) for lane in CASE_LANES}

    def check_go(findings: list[dict]) -> None:
        assert findings == []

    return ReplySet("openai", replies, check_go)


def others_kept(findings: list[dict]) -> None:
    """失敗的那個 lane 之外，另外兩個 lane 的 finding 都在。"""
    assert len(findings) == 2, findings


def http_500() -> ReplySet:
    replies = one_finding_each("openai")
    body = b'{"error": {"message": "fake server error"}}'
    replies["beta"] = LaneReply(Reply(body, status=500), "fake server error", ".error")
    return ReplySet("openai", replies, others_kept, ("beta", "generate"))


def wrong_lane_id() -> ReplySet:
    replies = one_finding_each("openai")
    replies["beta"] = plain("openai", lane_text("another-lane", finding("misaddressed", line=20)))
    return ReplySet("openai", replies, others_kept, ("beta", "parse"))


def anthropic_first_block_not_text() -> ReplySet:
    replies = one_finding_each("anthropic")
    body = json.loads(provider_reply("anthropic", replies["beta"].text))
    # 後面的文字區塊是合法的回應：讀了它就會誤判成完成。
    body["content"].insert(0, {"type": "thinking", "thinking": "hmm", "signature": "fake"})
    replies["beta"] = LaneReply(
        Reply(json.dumps(body).encode()), "unexpected content type", ".error"
    )
    return ReplySet("anthropic", replies, others_kept, ("beta", "generate"))


def openai_two_messages() -> ReplySet:
    replies = one_finding_each("openai")
    text = replies["beta"].text
    half = len(text) // 2
    body = json.loads(provider_reply("openai", text[:half]))
    second = json.loads(provider_reply("openai", text[half:]))
    body["output"] += second["output"]
    replies["beta"] = LaneReply(Reply(json.dumps(body).encode()), text)

    def check_go(findings: list[dict]) -> None:
        assert len(findings) == 3, findings

    return ReplySet("openai", replies, check_go)


def lone_surrogates() -> ReplySet:
    replies = one_finding_each("openai")
    text = lane_text("beta", finding("bad \ud800 title", file="src/bad\udfff.go", line=20))
    mark = "REPLY-TEXT"
    # HTTP 回應本文的文字欄位裡是 \ud800 這樣的跳脫，不是再跳脫一次的反斜線。
    body = provider_reply("openai", mark).replace(mark.encode(), json.dumps(text)[1:-1].encode())
    assert b"\\ud800" in body and b"\\\\ud800" not in body
    decoded = text.replace("\ud800", "\ufffd").replace("\udfff", "\ufffd")
    replies["beta"] = LaneReply(Reply(body), decoded)

    def check_go(findings: list[dict]) -> None:
        assert "src/bad\ufffd.go" in [f["file"] for f in findings], findings

    return ReplySet("openai", replies, check_go)


REPLY_SETS = {
    "1-merged-duplicates-no-line-long-path": merged_duplicates,
    "2-no-findings": no_findings,
    "3-lane-http-500": http_500,
    "4-lane-id-mismatch": wrong_lane_id,
    "5-anthropic-first-block-not-text": anthropic_first_block_not_text,
    "6-openai-two-messages": openai_two_messages,
    "7-lone-surrogates": lone_surrogates,
}


def helper_environment(home: Path, provider: str) -> dict[str, str]:
    """dump 與 replay 用同一組環境，兩邊的 provider、模型與 input 才相同。"""
    return {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "TMPDIR": str(home),
        "AI_PROVIDER": provider,
    }


def port_environment(home: Path) -> dict[str, str]:
    return {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "TMPDIR": str(home),
        "AI_PROVIDER_KEY": FAKE_KEY,
        "NO_PROXY": "127.0.0.1,localhost",
    }


@dataclass(frozen=True)
class Port:
    """一組回應的移植圖那一邊：dump 好的 prompt 目錄與假伺服器。"""

    server: FakeProviderServer
    gohelper: Path
    dump_dir: Path
    provider: str
    home: Path

    def run(
        self, runs_dir: Path, replies: dict[str, LaneReply], helper: Path | None = None
    ) -> tuple[subprocess.CompletedProcess[bytes], list[str]]:
        """跑一次，回傳結果與依序收到請求的 lane。helper 給別的程式時取代 gohelper。"""
        manifest = json.loads((self.dump_dir / "manifest.json").read_bytes())
        lane_of = {
            (self.dump_dir / p["file"]).read_bytes().decode(): p["lane"]
            for p in manifest["cases"][0]["prompts"]
        }

        def lane_for(request: RecordedRequest) -> str:
            return lane_of[sent_prompt(self.provider, request)]

        self.server.respond = lambda request: replies[lane_for(request)].http
        before = len(self.server.requests)
        base_url = self.server.url + ("/v1" if self.provider == "openai" else "")
        result = run_graph_port(
            port_environment(self.home),
            helper or self.gohelper,
            self.dump_dir,
            runs_dir,
            base_url,
        )
        return result, [lane_for(request) for request in self.server.requests[before:]]


def dumped_port(
    server: FakeProviderServer, gohelper: Path, case_set: Path, home: Path, provider: str
) -> Port:
    dump_dir = home / "prompts"
    subprocess.run(
        [str(gohelper), "dump", str(dump_dir)],
        cwd=case_set,
        env=helper_environment(home, provider),
        check=True,
    )
    return Port(server, gohelper, dump_dir, provider, home)


def go_replay(port: Port, case_set: Path, replies: dict[str, LaneReply]) -> dict[str, Any]:
    directory = port.home / "replies"
    directory.mkdir()
    for lane, reply in replies.items():
        (directory / f"{lane}{reply.suffix}").write_bytes(reply.text.encode("utf-8"))
    result = subprocess.run(
        [str(port.gohelper), "replay", CASE_ID, str(directory)],
        cwd=case_set,
        env=helper_environment(port.home, port.provider),
        capture_output=True,
        timeout=60,
        check=True,
    )
    return json.loads(result.stdout)


def case_lines(result: subprocess.CompletedProcess[bytes]) -> list[dict[str, Any]]:
    """stdout 裡有 case 欄位的行。"""
    lines = [json.loads(line) for line in result.stdout.splitlines()]
    return [line for line in lines if "case" in line]


def graph_lines(runs_dir: Path) -> list[dict[str, Any]]:
    file = runs_dir / "graph.jsonl"
    if not file.exists():
        return []
    return [json.loads(line) for line in file.read_bytes().splitlines()]


def written_line(runs_dir: Path) -> dict[str, Any]:
    """完成的一次在 graph.jsonl 寫下的那一行。"""
    file = runs_dir / "graph.jsonl"
    assert file.is_file(), f"完成的審查沒有寫出結果行：{file.name} 不存在"
    [line] = graph_lines(runs_dir)
    return line


@pytest.mark.parametrize("name", REPLY_SETS)
def test_same_replies_same_result(
    name: str, fake_server: FakeProviderServer, case_set: Path, gohelper: Path, tmp_path: Path
) -> None:
    reply_set = REPLY_SETS[name]()
    port = dumped_port(fake_server, gohelper, case_set, tmp_path, reply_set.provider)

    # Go 版先確認：比較的另一邊真的試到這一組要試的事。
    go = go_replay(port, case_set, reply_set.replies)
    assert go["complete"] is (reply_set.failed is None), go
    assert (go["line"] is None) is (reply_set.failed is not None), go
    reply_set.check_go(go["findings"])

    runs_dir = tmp_path / "runs"
    result, lanes = port.run(runs_dir, reply_set.replies)
    stderr = result.stderr.decode(errors="replace")
    # 一個 lane 失敗時，其他 lane 照跑。
    assert lanes == list(CASE_LANES), stderr
    [line] = case_lines(result)
    assert line["complete"] is go["complete"], stderr
    assert line["findings"] == go["findings"]

    if reply_set.failed is None:
        assert result.returncode == 0, stderr
        assert line["failed_lanes"] == []
        written = written_line(runs_dir)
        written_at = datetime.fromisoformat(written.pop("time"))
        assert written_at.utcoffset() == timedelta(0), "time 不是 UTC"
        assert written == {key: value for key, value in go["line"].items() if key != "time"}
        return

    assert result.returncode != 0, stderr
    [failed] = line["failed_lanes"]
    assert set(failed.values()) == set(reply_set.failed), failed
    assert graph_lines(runs_dir) == [], "未完成的審查寫了結果行"
    # 對照：同一份 prompt 在每個 lane 都合法時會寫出結果行，上面的「沒有行」才分辨得出結果。
    control_dir = tmp_path / "control-runs"
    port.run(control_dir, one_finding_each(reply_set.provider))
    written_line(control_dir)


@pytest.mark.parametrize(
    "script",
    ["exit 2", "kill -KILL $$"],
    ids=["exit-code-2", "crash"],
)
def test_helper_failure_stops_the_run(
    script: str, fake_server: FakeProviderServer, case_set: Path, gohelper: Path, tmp_path: Path
) -> None:
    """REQ-03：輔助程式自己失敗不是 lane 失敗，整個指令停止。"""
    port = dumped_port(fake_server, gohelper, case_set, tmp_path, "openai")
    broken = tmp_path / "broken-helper"
    broken.write_text(f"#!/bin/sh\n{script}\n", encoding="utf-8")
    broken.chmod(0o700)

    runs_dir = tmp_path / "runs"
    result, lanes = port.run(runs_dir, one_finding_each("openai"), helper=broken)

    assert result.returncode != 0
    assert lanes == [CASE_LANES[0]], "停止之後還送了請求"
    assert case_lines(result) == [], "輔助程式的失敗被當成一次審查的結果"
    assert graph_lines(runs_dir) == []
