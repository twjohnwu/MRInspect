"""用量檔 usage.jsonl 與總計（REQ-08）。

每次模型呼叫一行，每次合併節點一行。行裡只有下面列出的欄位，不放 prompt、回應或錯誤文字。
"""

from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from graph_port import results

# 總計只算移植圖的行。
COUNTED_GRAPH = "port"
# 模型呼叫的節點；合併節點不是呼叫。
CALL_NODE = "lane"
OUTCOMES = ("ok", "generate", "parse")
_TOKENS = ("input_tokens", "output_tokens")


class UsageWriteError(Exception):
    """用量檔寫不進去。訊息是固定文字，會進 checkpoint。"""


def usage_file(runs_dir: Path) -> Path:
    return runs_dir / "usage.jsonl"


@dataclass(frozen=True)
class Recorder:
    """一個指令的用量行共用的部分。"""

    file: Path
    manifest: str  # manifest 檔的 sha256
    graph: str  # "port" 或 "extended"

    def record(
        self,
        *,
        thread: str,
        case: str,
        run: int,
        node: str,
        duration_ms: int,
        lane: str | None = None,
        attempt: int | None = None,
        outcome: str = "ok",
        input_tokens: int | None = None,
        output_tokens: int | None = None,
    ) -> None:
        line = {
            "manifest": self.manifest,
            "graph": self.graph,
            "thread_id": thread,
            "case": case,
            "run": run,
            "node": node,
            "lane": lane,
            "attempt": attempt,
            "outcome": outcome,
            "duration_ms": duration_ms,
            "input_tokens": input_tokens,
            "output_tokens": output_tokens,
            "time": datetime.now(UTC).isoformat(),
        }
        try:
            results.append(self.file, line)
        except OSError:
            raise UsageWriteError("the usage file cannot be written") from None


# 一行用量應有的欄位。
_FIELDS = frozenset(
    ("manifest", "graph", "thread_id", "case", "run", "node", "lane", "attempt", "outcome")
    + ("duration_ms", "time")
    + _TOKENS
)


def _valid(line: Any) -> dict[str, Any] | None:
    """缺欄位，或總計要用的欄位型別不對的行是 None。"""
    if not isinstance(line, dict) or not _FIELDS <= line.keys():
        return None
    if not all(isinstance(line[name], str) for name in ("manifest", "graph", "node", "outcome")):
        return None
    if line["outcome"] not in OUTCOMES:
        return None
    # bool 是 int 的子類別，不能用 isinstance。
    if not all(line[name] is None or type(line[name]) is int for name in _TOKENS):
        return None
    return line


def _sum(calls: list[dict[str, Any]]) -> dict[str, int]:
    """呼叫次數與 token 的和；null 不加。"""
    return {
        "calls": len(calls),
        **{
            name: sum(call[name] for call in calls if call[name] is not None) for name in _TOKENS
        },
    }


def totals(file: Path, manifest: str) -> dict[str, Any]:
    """stdout 最後一行：目前 manifest 的移植圖模型呼叫，包含之前的執行寫的行。"""
    calls = [
        line
        for line in results.read(file, _valid)
        if line["manifest"] == manifest
        and line["graph"] == COUNTED_GRAPH
        and line["node"] == CALL_NODE
    ]
    by_outcome = {name: [c for c in calls if c["outcome"] == name] for name in OUTCOMES}
    without_usage = sum(any(c[name] is None for name in _TOKENS) for c in by_outcome["ok"])
    return {
        "usage_totals": {
            **_sum(by_outcome["ok"]),
            "calls_without_usage": without_usage,
            "generate": _sum(by_outcome["generate"]),
            "parse": _sum(by_outcome["parse"]),
        }
    }
