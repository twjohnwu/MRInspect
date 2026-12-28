"""結果行（REQ-08）：與 Go 狀態檔同格式，一行代表一次完成的審查。"""

import json
import os
from collections.abc import Mapping
from datetime import UTC, datetime
from pathlib import Path
from typing import Any


def result_line(review: Mapping[str, Any], findings: list[dict]) -> dict[str, Any]:
    """欄位同 internal/qualityeval/state.go 的 record；findings 是 gohelper merge 的原樣。"""
    return {
        "provider": review["provider"],
        "model": review["model"],
        "mode": "multi",
        "input": review["input"],
        "run": review["run"],
        "case": review["case"],
        "findings": findings,
        "structured": True,
        "time": datetime.now(UTC).isoformat(),
    }


def append(file: Path, line: dict[str, Any]) -> None:
    with file.open("a", encoding="ascii") as stream:
        stream.write(json.dumps(line) + "\n")
        stream.flush()
        os.fsync(stream.fileno())
