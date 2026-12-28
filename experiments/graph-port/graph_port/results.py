"""結果行（REQ-08）：與 Go 狀態檔同格式，一行代表一次完成的審查。"""

import json
import os
import sys
from collections.abc import Mapping
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

MODE = "multi"

# 「這一次已有結果行」的鍵：provider、model、mode、input、run。
Key = tuple[str, str, str, str, int]


class ResultError(Exception):
    """結果檔存在但讀不到。"""


def result_file(runs_dir: Path, attempts: int) -> Path:
    """嘗試超過 1 次的結果不能與 Go 版比較，另存一個檔（REQ-05）。"""
    return runs_dir / ("graph.jsonl" if attempts == 1 else f"graph-attempts-{attempts}.jsonl")


def key(provider: str, model: str, input_hash: str, run: int, mode: str = MODE) -> Key:
    return (provider, model, mode, input_hash, run)


def result_line(review: Mapping[str, Any], findings: list[dict]) -> dict[str, Any]:
    """欄位同 internal/qualityeval/state.go 的 record；findings 是 gohelper merge 的原樣。"""
    return {
        "provider": review["provider"],
        "model": review["model"],
        "mode": MODE,
        "input": review["input"],
        "run": review["run"],
        "case": review["case"],
        "findings": findings,
        "structured": True,
        "time": datetime.now(UTC).isoformat(),
    }


def _valid(line: Any) -> bool:
    """每個欄位都在而且型別正確，條件同 state.go 的 record.valid。"""
    if not isinstance(line, dict):
        return False
    texts = ("provider", "model", "mode", "input", "case", "time")
    if not all(isinstance(line.get(name), str) and line[name] for name in texts):
        return False
    findings = line.get("findings")
    if not isinstance(findings, list) or not all(isinstance(item, dict) for item in findings):
        return False
    # bool 是 int 的子類別，不能用 isinstance。
    if type(line.get("run")) is not int or line["run"] < 1:
        return False
    if not isinstance(line.get("structured"), bool):
        return False
    try:
        return datetime.fromisoformat(line["time"]).year > 1
    except ValueError:
        return False


def load(file: Path) -> dict[Key, dict[str, Any]]:
    """讀出結果行。檔案不存在是空的；讀不懂的行略過並警告行號；同一個鍵取最後一行。"""
    try:
        data = file.read_bytes()
    except FileNotFoundError:
        return {}
    except OSError as exc:
        # 當成沒有結果行往下跑，會把存過的審查再送一次。
        raise ResultError(f"cannot read {file}: {exc.strerror}") from None
    stored = {}
    for number, raw in enumerate(data.split(b"\n"), start=1):
        if not raw.strip():
            continue
        try:
            line = json.loads(raw)
        except (ValueError, RecursionError):
            line = None
        if not _valid(line):
            # 只印行號，內容可能有模型寫的文字。
            print(f"graph_port: {file}: line {number} skipped", file=sys.stderr)
            continue
        slot = key(line["provider"], line["model"], line["input"], line["run"], line["mode"])
        stored[slot] = line
    return stored


def append(file: Path, line: dict[str, Any]) -> None:
    with file.open("a", encoding="ascii") as stream:
        stream.write(json.dumps(line) + "\n")
        stream.flush()
        os.fsync(stream.fileno())
