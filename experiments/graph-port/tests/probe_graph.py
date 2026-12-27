"""試驗用的小圖：分派 lane → 合併 →（可選）中斷。測試與子行程共用。"""

from collections.abc import Awaitable, Callable
from typing import Annotated, Any, TypedDict

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.graph import END, START, StateGraph
from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Send, interrupt

# 刻意不照字母順序，才分得出「依 Send 的順序」與「依名稱排序」。
LANES = ("lane-c", "lane-a", "lane-b")

INITIAL_STATE = {"case": "case-1", "run": 1, "input": "only-in-state"}


def merge_by_lane(old: dict[str, dict], new: dict[str, dict]) -> dict[str, dict]:
    return {**old, **new}


class ProbeState(TypedDict, total=False):
    case: str
    run: int
    input: str
    lane_results: Annotated[dict[str, dict], merge_by_lane]
    merged: list[str]
    confirmed: Any


def lane_payload(lane: str) -> dict[str, Any]:
    return {"case": INITIAL_STATE["case"], "run": INITIAL_STATE["run"], "lane": lane}


def lane_result(lane: str) -> dict[str, Any]:
    return {"lane_results": {lane: {"ok": True}}}


def thread(thread_id: str) -> dict[str, Any]:
    return {"configurable": {"thread_id": thread_id}}


def confirm(state: ProbeState) -> dict[str, Any]:
    return {"confirmed": interrupt("confirm")}


def build_graph(
    saver: BaseCheckpointSaver,
    lane: Callable[..., Awaitable[dict[str, Any]]],
    *,
    lane_timeout: float | None = None,
    confirm: Callable[[ProbeState], dict[str, Any]] | None = None,
) -> CompiledStateGraph:
    """每個 LANES 各一個 lane 節點，全部結束後合併；有給 confirm 才接上它。"""

    async def merge(state: ProbeState) -> dict[str, Any]:
        return {"merged": sorted(state["lane_results"])}

    graph = StateGraph(ProbeState)
    graph.add_node("lane", lane, timeout=lane_timeout)
    graph.add_node("merge", merge)
    graph.add_conditional_edges(
        START, lambda state: [Send("lane", lane_payload(lane)) for lane in LANES], ["lane"]
    )
    graph.add_edge("lane", "merge")
    if confirm is None:
        graph.add_edge("merge", END)
    else:
        graph.add_node("confirm", confirm)
        graph.add_edge("merge", "confirm")
        graph.add_edge("confirm", END)
    return graph.compile(checkpointer=saver)
