"""結果行（REQ-08）、延伸圖的行（REQ-07），與三個 JSON 行檔案共用的附加與讀取。"""

import json
import os
import sys
from collections.abc import Callable, Hashable, Iterator, Mapping
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

MODE = "multi"

# 「這一次已有結果行」的鍵：provider、model、mode、input、run。
Key = tuple[str, str, str, str, int]


class ResultError(Exception):
    """結果檔或用量檔存在但讀不到。"""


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


def extended_file(runs_dir: Path) -> Path:
    return runs_dir / "extended.jsonl"


def high_ids(merged: list[dict]) -> list[int]:
    """high finding 的 id，也就是它在合併結果裡的位置。"""
    return [position for position, item in enumerate(merged) if item["severity"] == "high"]


def extended_line(thread: str, review: Mapping[str, Any]) -> dict[str, Any]:
    """延伸圖的行：合併結果全部保留，每筆只多 id 與 status。"""
    confirmed = review.get("confirmed", [])
    high = set(high_ids(review["merged"]))
    findings = []
    for position, item in enumerate(review["merged"]):
        status = None
        if position in high:
            status = "confirmed" if position in confirmed else "unconfirmed"
        findings.append({**item, "id": position, "status": status})
    return {
        "thread_id": thread,
        "provider": review["provider"],
        "model": review["model"],
        "input": review["input"],
        "case": review["case"],
        "run": review["run"],
        "findings": findings,
        "time": datetime.now(UTC).isoformat(),
    }


def _complete(line: Any, texts: tuple[str, ...]) -> bool:
    """texts 與 findings、run、time 都在而且型別正確。"""
    if not isinstance(line, dict):
        return False
    if not all(isinstance(line.get(name), str) and line[name] for name in texts):
        return False
    findings = line.get("findings")
    if not isinstance(findings, list) or not all(isinstance(item, dict) for item in findings):
        return False
    # bool 是 int 的子類別，不能用 isinstance。
    if type(line.get("run")) is not int or line["run"] < 1:
        return False
    try:
        return datetime.fromisoformat(line["time"]).year > 1
    except ValueError:
        return False


def _result_key(line: Any) -> Key | None:
    """欄位的條件同 state.go 的 record.valid；不合的行是 None。"""
    texts = ("provider", "model", "mode", "input", "case", "time")
    if not _complete(line, texts) or not isinstance(line.get("structured"), bool):
        return None
    return key(line["provider"], line["model"], line["input"], line["run"], line["mode"])


def _thread_key(line: Any) -> str | None:
    texts = ("thread_id", "provider", "model", "input", "case", "time")
    return line["thread_id"] if _complete(line, texts) else None


def load(file: Path) -> dict[Key, dict[str, Any]]:
    """讀出結果行。"""
    return _load(file, _result_key)


def load_extended(file: Path) -> dict[str, dict[str, Any]]:
    """讀出延伸圖的行，鍵是 thread_id。"""
    return _load(file, _thread_key)


def _load(
    file: Path, key_of: Callable[[Any], Hashable | None]
) -> dict[Any, dict[str, Any]]:
    """同一個鍵取最後一行。"""

    def keyed(line: Any) -> tuple[Hashable, dict[str, Any]] | None:
        slot = key_of(line)
        return None if slot is None else (slot, line)

    return dict(read(file, keyed))


def read[T](file: Path, accept: Callable[[Any], T | None]) -> Iterator[T]:
    """逐行交出 accept 的結果。

    檔案不存在是空的；不是 JSON 或 accept 回傳 None 的行略過並警告行號。
    """
    try:
        data = file.read_bytes()
    except FileNotFoundError:
        return
    except OSError as exc:
        # 當成沒有結果行往下跑，會把存過的審查再送一次。
        raise ResultError(f"cannot read {file}: {exc.strerror}") from None
    for number, raw in enumerate(data.split(b"\n"), start=1):
        if not raw.strip():
            continue
        try:
            line = json.loads(raw)
        except (ValueError, RecursionError):
            line = None
        accepted = accept(line)
        if accepted is None:
            # 只印行號，內容可能有模型寫的文字。
            print(f"graph_port: {file}: line {number} skipped", file=sys.stderr)
            continue
        yield accepted


def append(file: Path, line: dict[str, Any]) -> None:
    """附加一行並 fsync；最後一個位元組不是換行時先補一個（internal/evalfile/jsonl.go）。"""
    data = json.dumps(line).encode("ascii") + b"\n"
    with file.open("a+b") as stream:
        if stream.seek(0, os.SEEK_END):
            stream.seek(-1, os.SEEK_END)
            if stream.read(1) != b"\n":
                data = b"\n" + data
        stream.write(data)
        stream.flush()
        os.fsync(stream.fileno())
