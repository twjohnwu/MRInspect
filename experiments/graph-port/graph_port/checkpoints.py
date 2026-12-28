"""checkpoint 檔與 thread_id（REQ-06）。"""

import hashlib
import json
import sqlite3
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from pathlib import Path

from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

from graph_port.manifest import Manifest

# 改了節點或 state 的形狀就要加一。
GRAPH_VERSION = 1


class CheckpointError(Exception):
    """checkpoint 檔打不開。"""


@asynccontextmanager
async def open_saver(file: Path) -> AsyncIterator[AsyncSqliteSaver]:
    """開檔並建好資料表；失敗時還沒有送出任何請求。"""
    try:
        file.parent.mkdir(parents=True, exist_ok=True)
        context = AsyncSqliteSaver.from_conn_string(str(file))
        saver = await context.__aenter__()
    except (OSError, sqlite3.Error) as exc:
        raise CheckpointError(f"cannot open {file}: {exc}") from None
    try:
        try:
            await saver.setup()
        except sqlite3.Error as exc:
            raise CheckpointError(f"cannot open {file}: {exc}") from None
        yield saver
    finally:
        await context.__aexit__(None, None, None)


def thread_id(
    graph: str, manifest: Manifest, case_id: str, run: int, attempts: int, version: int
) -> str:
    case = manifest.cases[case_id]
    content = {
        "provider": manifest.provider,
        "model": manifest.model,
        "input": case["input"],
        "prompts": [[p["lane"], p["sha256"]] for p in case["prompts"]],
        "settings": manifest.settings,
        "attempts": attempts,
        "graph": graph,
        "graph_version": version,
    }
    encoded = json.dumps(content, sort_keys=True, separators=(",", ":")).encode()
    return f"{graph}:{case_id}:{run}:{hashlib.sha256(encoded).hexdigest()[:16]}"
