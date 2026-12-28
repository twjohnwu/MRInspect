"""checkpoint 檔、thread_id、狀態的判斷與刪除（REQ-06）。"""

import hashlib
import json
import sqlite3
from collections.abc import AsyncIterator, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass
from enum import Enum, auto
from pathlib import Path
from typing import Any

from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver
from langgraph.graph.state import CompiledStateGraph
from langgraph.types import StateSnapshot

from graph_port.manifest import Manifest

# 改了節點或 state 的形狀就要加一。
GRAPH_VERSION = 1


class CheckpointError(Exception):
    """checkpoint 檔打不開。"""


class State(Enum):
    """一個 thread_id 的 checkpoint 停在哪裡；已結束的再分 lane 是否都成功。"""

    NONE = auto()
    PARTIAL = auto()
    FINISHED_OK = auto()
    FINISHED_FAILED = auto()
    INTERRUPTED = auto()


@dataclass(frozen=True)
class Saved:
    state: State
    values: dict[str, Any]  # checkpoint 裡的 graph state


# 圖的合併之後還有節點時，用來認出「那個節點還沒跑」的 state。
Unfinished = Callable[[dict[str, Any]], bool]


def _classify(snapshot: StateSnapshot, unfinished: Unfinished | None) -> State:
    if snapshot.created_at is None:
        return State.NONE
    if snapshot.interrupts:
        return State.INTERRUPTED
    # next 是空的不代表跑完：各 lane 的寫入都落地、下一個 checkpoint 還沒寫時，
    # next 也是空的。要看 merge 寫的 findings 在不在。
    if snapshot.next or "findings" not in snapshot.values:
        return State.PARTIAL
    if unfinished is not None and unfinished(snapshot.values):
        return State.PARTIAL
    lanes = snapshot.values["lane_results"].values()
    return State.FINISHED_OK if all(lane["ok"] for lane in lanes) else State.FINISHED_FAILED


def config(thread: str) -> dict[str, Any]:
    """configurable 的簡單值會複製進 checkpoint，只放 thread_id。"""
    return {"configurable": {"thread_id": thread}}


async def read(
    graph: CompiledStateGraph, thread: str, unfinished: Unfinished | None = None
) -> Saved:
    snapshot = await graph.aget_state(config(thread))
    return Saved(_classify(snapshot, unfinished), snapshot.values)


async def delete(graph: CompiledStateGraph, thread: str) -> None:
    """只能在背景寫入都結束之後呼叫，否則寫入可能在刪除之後才落地。

    ainvoke 正常返回時寫入已經結束；被取消（逾時）時不一定，由呼叫端等。
    """
    await graph.checkpointer.adelete_thread(thread)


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
