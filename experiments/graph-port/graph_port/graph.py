"""移植圖（REQ-03）：每個啟用的 lane 一個節點，全部結束後合併。"""

import asyncio
import sys
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Annotated, Any, TypedDict

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.graph import END, START, StateGraph
from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Send

from graph_port import helper
from graph_port.clock import ClockError, Pacer
from graph_port.manifest import Manifest, PromptError
from graph_port.providers import ProviderError, Reply


class LaneResult(TypedDict):
    ok: bool
    kind: str | None  # "generate" 或 "parse"；ok 時是 None
    findings: list[dict]


def merge_by_lane(old: dict[str, LaneResult], new: dict[str, LaneResult]) -> dict[str, LaneResult]:
    return {**old, **new}


class ReviewState(TypedDict, total=False):
    case: str
    run: int
    provider: str
    model: str
    input: str
    lane_results: Annotated[dict[str, LaneResult], merge_by_lane]
    merged: list[dict]
    findings: list[dict]


@dataclass
class Deps:
    """不進 state 的東西，由建圖的函式以閉包帶入。"""

    manifest: Manifest
    generate: Callable[[str, str], Awaitable[Reply]]  # (prompt, model)；key 在裡面
    helper: Path
    pacer: Pacer
    attempts: int  # 每個 lane 的嘗試次數
    lock: asyncio.Lock = field(default_factory=asyncio.Lock)  # 一次一個 lane
    failure: type[Exception] | None = None  # 讓整個指令停止的例外類別
    requests: int = 0  # 這個行程已送出的請求數


def build_graph(saver: BaseCheckpointSaver, deps: Deps) -> CompiledStateGraph:
    manifest = deps.manifest

    async def attempt(lane: str, prompt: str, model: str) -> LaneResult:
        await deps.pacer.wait()  # 緊接著就是請求
        deps.requests += 1
        try:
            reply = await deps.generate(prompt, model)
        except ProviderError as exc:
            print(exc, file=sys.stderr)  # 請求失敗的訊息只在這裡印
            return {"ok": False, "kind": "generate", "findings": []}
        parsed = await helper.parse(deps.helper, lane, reply.text)
        if not parsed["ok"]:
            return {"ok": False, "kind": "parse", "findings": []}
        return {"ok": True, "kind": None, "findings": parsed["findings"]}

    async def review_lane(case_id: str, lane: str) -> LaneResult:
        """失敗就重送原本的 prompt，回傳最後一次嘗試的結果。"""
        entry = manifest.prompt_entry(case_id, lane)
        prompt = manifest.read_prompt(entry)
        for _ in range(deps.attempts):
            result = await attempt(lane, prompt, entry["model"])
            if result["ok"]:
                break
        return result

    async def lane_node(payload: dict[str, Any]) -> dict[str, Any]:
        async with deps.lock:
            if deps.failure is not None:
                raise deps.failure("another lane stopped the run")
            try:
                result = await review_lane(payload["case"], payload["lane"])
            except (helper.HelperError, PromptError, ClockError) as exc:
                deps.failure = type(exc)  # 放開鎖之前設旗標
                raise
        return {"lane_results": {payload["lane"]: result}}

    async def merge_node(state: ReviewState) -> dict[str, Any]:
        results = [
            {"lane": lane, "findings": result["findings"]}
            for lane, result in state["lane_results"].items()
            if result["ok"]
        ]
        output = await helper.merge(deps.helper, manifest.lane_order, results)
        return {"merged": output["merged"], "findings": output["findings"]}

    def dispatch(state: ReviewState) -> list[Send]:
        return [
            Send("lane", {"case": state["case"], "run": state["run"], "lane": lane})
            for lane in manifest.enabled_lanes
        ]

    graph = StateGraph(ReviewState)
    graph.add_node("lane", lane_node)
    graph.add_node("merge", merge_node)
    graph.add_conditional_edges(START, dispatch, ["lane"])
    graph.add_edge("lane", "merge")
    graph.add_edge("merge", END)
    return graph.compile(checkpointer=saver)
