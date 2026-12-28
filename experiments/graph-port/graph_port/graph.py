"""移植圖（REQ-03）：每個啟用的 lane 一個節點，全部結束後合併。"""

import asyncio
import sys
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Annotated, Any, TypedDict

from langchain_core.runnables import RunnableConfig
from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.graph import END, START, StateGraph
from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Send

from graph_port import helper
from graph_port.clock import Clock, ClockError, Pacer
from graph_port.manifest import Manifest, PromptError
from graph_port.providers import ProviderError, Reply
from graph_port.usage import CALL_NODE, Recorder, UsageWriteError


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
    clock: Clock  # 用量行的耗時，與 pacer 是同一個
    usage: Recorder
    attempts: int  # 每個 lane 的嘗試次數
    lock: asyncio.Lock = field(default_factory=asyncio.Lock)  # 一次一個 lane
    failure: type[Exception] | None = None  # 讓整個指令停止的例外類別
    requests: int = 0  # 這個行程已送出的請求數


def review_graph(state_schema: type[ReviewState], deps: Deps | None) -> StateGraph:
    """兩張圖共用的部分：分派、lane 節點與合併節點。合併之後的邊由呼叫端接。

    deps 是 None 時 lane 與合併節點不能執行，只給停在它們之後的續跑用（resume）。
    """

    def milliseconds(started: float, ended: float) -> int:
        return round((ended - started) * 1000)

    async def attempt(prompt: str, model: str, called: dict[str, Any]) -> LaneResult:
        """called 是這次呼叫的用量行裡，呼叫前就知道的欄位。"""
        await deps.pacer.wait()  # 緊接著就是請求
        deps.requests += 1
        started = deps.clock.now()  # 在等待之後，耗時不含間隔
        reply, ended, outcome = None, None, "generate"
        try:
            reply = await deps.generate(prompt, model)
            ended = deps.clock.now()
            outcome = "parse"
            parsed = await helper.parse(deps.helper, called["lane"], reply.text)
            if not parsed["ok"]:
                return {"ok": False, "kind": "parse", "findings": []}
            outcome = "ok"
            return {"ok": True, "kind": None, "findings": parsed["findings"]}
        except ProviderError as exc:
            print(exc, file=sys.stderr)  # 請求失敗的訊息只在這裡印
            return {"ok": False, "kind": "generate", "findings": []}
        finally:
            # 請求送出去就用掉額度，審查逾時（取消）或 gohelper 失敗也要有一行。
            deps.usage.record(
                **called,
                outcome=outcome,
                duration_ms=milliseconds(
                    started, deps.clock.now() if ended is None else ended
                ),
                input_tokens=None if reply is None else reply.input_tokens,
                output_tokens=None if reply is None else reply.output_tokens,
            )

    async def review_lane(thread: str, case_id: str, run: int, lane: str) -> LaneResult:
        """失敗就重送原本的 prompt，回傳最後一次嘗試的結果。"""
        entry = deps.manifest.prompt_entry(case_id, lane)
        prompt = deps.manifest.read_prompt(entry)
        for number in range(1, deps.attempts + 1):
            called = {"thread": thread, "case": case_id, "run": run, "node": CALL_NODE}
            called |= {"lane": lane, "attempt": number}
            result = await attempt(prompt, entry["model"], called)
            if result["ok"]:
                break
        return result

    async def lane_node(payload: dict[str, Any], config: RunnableConfig) -> dict[str, Any]:
        async with deps.lock:
            if deps.failure is not None:
                raise deps.failure("another lane stopped the run")
            try:
                result = await review_lane(
                    config["configurable"]["thread_id"],
                    payload["case"],
                    payload["run"],
                    payload["lane"],
                )
            except (helper.HelperError, PromptError, ClockError, UsageWriteError) as exc:
                deps.failure = type(exc)  # 放開鎖之前設旗標
                raise
        return {"lane_results": {payload["lane"]: result}}

    async def merge_node(state: ReviewState, config: RunnableConfig) -> dict[str, Any]:
        results = [
            {"lane": lane, "findings": result["findings"]}
            for lane, result in state["lane_results"].items()
            if result["ok"]
        ]
        started = deps.clock.now()
        output = await helper.merge(deps.helper, deps.manifest.lane_order, results)
        deps.usage.record(
            thread=config["configurable"]["thread_id"],
            case=state["case"],
            run=state["run"],
            node="merge",
            duration_ms=milliseconds(started, deps.clock.now()),
        )
        return {"merged": output["merged"], "findings": output["findings"]}

    def dispatch(state: ReviewState) -> list[Send]:
        return [
            Send("lane", {"case": state["case"], "run": state["run"], "lane": lane})
            for lane in deps.manifest.enabled_lanes
        ]

    graph = StateGraph(state_schema)
    graph.add_node("lane", lane_node)
    graph.add_node("merge", merge_node)
    graph.add_conditional_edges(START, dispatch, ["lane"])
    graph.add_edge("lane", "merge")
    return graph


def build_graph(saver: BaseCheckpointSaver, deps: Deps) -> CompiledStateGraph:
    """移植圖：合併之後就結束。"""
    graph = review_graph(ReviewState, deps)
    graph.add_edge("merge", END)
    return graph.compile(checkpointer=saver)
