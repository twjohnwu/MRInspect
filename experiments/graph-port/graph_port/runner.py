"""圖外的迴圈：一次處理一個（題、第幾次），每次在 stdout 印一行。"""

import asyncio
import json
import sys
from collections.abc import Callable, Sequence
from dataclasses import dataclass, field
from enum import Enum, auto
from pathlib import Path
from typing import Any

from langgraph.graph.state import CompiledStateGraph

from graph_port import checkpoints, results
from graph_port.manifest import Manifest

# 送出的審查連續這麼多次未完成就不再送（internal/qualityeval/run.go）。
STOP_AFTER_INCOMPLETE = 3
# 一次審查的時限：這個秒數加上間隔乘以啟用的 lane 數（internal/qualityeval/review.go）。
BASE_REVIEW_TIMEOUT = 600.0


@dataclass(frozen=True)
class Options:
    """一個指令的執行設定。"""

    case_ids: list[str]  # 依 manifest 的順序
    runs: int
    attempts: int
    review_timeout: float  # 秒，以實際時間計
    graph_version: int
    result_file: Path


@dataclass(frozen=True)
class Outcome:
    """stdout 一行裡，題與次以外的欄位。"""

    origin: str  # "sent"、"stored"、"checkpoint" 或 "not_run"
    complete: bool
    failed_lanes: list[dict[str, str]] = field(default_factory=list)
    findings: list[dict] = field(default_factory=list)


class Action(Enum):
    """開始一次審查時要做的事（spec.md 的 decision table）。"""

    REUSE_LINE = auto()  # 沿用結果行
    START = auto()  # 從頭執行
    RESUME = auto()  # 只跑剩下的部分
    WRITE_FROM_CHECKPOINT = auto()  # 從 checkpoint 補寫結果行
    RESTART = auto()  # 刪掉 checkpoint，從頭執行
    SHOW_WAITING = auto()  # 再印一次清單（只有延伸圖）


# 沒有結果行時。上次逾時的已經刪掉，所以是 NONE。
_ACTIONS = {
    checkpoints.State.NONE: Action.START,
    checkpoints.State.PARTIAL: Action.RESUME,
    checkpoints.State.FINISHED_OK: Action.WRITE_FROM_CHECKPOINT,
    checkpoints.State.FINISHED_FAILED: Action.RESTART,
    checkpoints.State.INTERRUPTED: Action.SHOW_WAITING,
}


def decide(has_line: bool, state: checkpoints.State) -> Action:
    """有結果行就不看 checkpoint。"""
    return Action.REUSE_LINE if has_line else _ACTIONS[state]


def send_order(case_ids: Sequence[str], runs: int) -> list[tuple[str, int]]:
    """每一題的第 1 次，再第 2 次。"""
    return [(case_id, number) for number in range(1, runs + 1) for case_id in case_ids]


def stop_rule(in_a_row: int, origin: str, complete: bool) -> tuple[int, bool]:
    """回傳新的連續未完成次數，以及是否不再送請求。只有送出去的審查改變次數。"""
    if origin == "sent":
        in_a_row = 0 if complete else in_a_row + 1
    return in_a_row, in_a_row >= STOP_AFTER_INCOMPLETE


def request_ceiling(unstored: int, lanes: int, attempts: int) -> int:
    """最多會送幾個請求：沒有結果行的次數乘以啟用的 lane 數，再乘以嘗試次數。"""
    return unstored * lanes * attempts


def _slot_key(manifest: Manifest, case_id: str, number: int) -> results.Key:
    case = manifest.cases[case_id]
    return results.key(manifest.provider, manifest.model, case["input"], number)


def _print_line(line: dict[str, Any]) -> None:
    # json.dumps 的 ASCII 跳脫不處理 DEL。
    print(json.dumps(line).replace("\x7f", "\\u007f"), flush=True)


def _failed_lanes(manifest: Manifest, state: dict[str, Any]) -> list[dict[str, str]]:
    lane_results = state["lane_results"]
    return [
        {"lane": lane, "kind": lane_results[lane]["kind"]}
        for lane in manifest.enabled_lanes
        if not lane_results[lane]["ok"]
    ]


async def _send(
    graph: CompiledStateGraph,
    thread: str,
    manifest: Manifest,
    options: Options,
    case_id: str,
    number: int,
    resume: bool,
    requests_sent: Callable[[], int],
) -> tuple[Outcome, dict[str, Any] | None]:
    """把一次審查交給圖。第二個值是圖結束時的 state，逾時的時候是 None。

    逾時或有 lane 失敗時刪掉 checkpoint，下一次從頭執行。
    """
    # 輸入是 None 就從 checkpoint 接著跑。
    initial = None
    if not resume:
        initial = {
            "case": case_id,
            "run": number,
            "provider": manifest.provider,
            "model": manifest.model,
            "input": manifest.cases[case_id]["input"],
        }
    before = requests_sent()

    def origin() -> str:
        """接著跑而沒有送出任何請求，結果就是來自 checkpoint。"""
        return "checkpoint" if resume and requests_sent() == before else "sent"

    tasks_before = asyncio.all_tasks()
    try:
        async with asyncio.timeout(options.review_timeout):
            state = await graph.ainvoke(initial, checkpoints.config(thread), durability="async")
    except TimeoutError:
        print(
            f"graph_port: {case_id} run {number}: review timed out after "
            f"{options.review_timeout:g} seconds",
            file=sys.stderr,
        )
        # 時限落在圖等背景寫入的時候，LangGraph 只取消等待，寫入還在跑。
        # 等這次審查開出的 task 都結束再刪，刪完才不會又有寫入落地。
        if pending := asyncio.all_tasks() - tasks_before:
            await asyncio.wait(pending)
        await checkpoints.delete(graph, thread)
        return Outcome(origin(), False), None
    failed = _failed_lanes(manifest, state)
    if failed:
        await checkpoints.delete(graph, thread)
    return Outcome(origin(), not failed, failed, state["findings"]), state


async def run(
    graph: CompiledStateGraph,
    manifest: Manifest,
    options: Options,
    requests_sent: Callable[[], int],
) -> bool:
    """回傳是否每一次都完成而且都存下來了。完成的一次在結果檔附加一行。

    requests_sent 回傳這個行程已送出的請求數。
    """
    stored = results.load(options.result_file)
    slots = send_order(options.case_ids, options.runs)
    unstored = sum(_slot_key(manifest, *slot) not in stored for slot in slots)
    ceiling = request_ceiling(unstored, len(manifest.enabled_lanes), options.attempts)
    print(f"graph_port: at most {ceiling} requests", file=sys.stderr, flush=True)

    in_a_row, stopped, unwritable, succeeded = 0, False, False, True
    for case_id, number in slots:
        line = stored.get(_slot_key(manifest, case_id, number))
        thread = checkpoints.thread_id(
            "port", manifest, case_id, number, options.attempts, options.graph_version
        )
        saved = checkpoints.Saved(checkpoints.State.NONE, {})
        if line is None:
            saved = await checkpoints.read(graph, thread)
        action = decide(line is not None, saved.state)
        review = None  # 要寫成結果行的 state
        if action is Action.REUSE_LINE:
            outcome = Outcome("stored", True, findings=line["findings"])
        # 停止之後只剩補寫結果行；寫不進結果行的話連補寫也不做。
        elif unwritable or (stopped and action is not Action.WRITE_FROM_CHECKPOINT):
            outcome = Outcome("not_run", False)
        elif action is Action.WRITE_FROM_CHECKPOINT:
            review = saved.values
            outcome = Outcome("checkpoint", True, findings=review["findings"])
        elif action is Action.SHOW_WAITING:
            raise NotImplementedError("the extended graph is not implemented yet")
        else:
            if action is Action.RESTART:
                # reducer 會留住舊的 lane 結果，先刪掉才是從頭執行。
                await checkpoints.delete(graph, thread)
            outcome, review = await _send(
                graph,
                thread,
                manifest,
                options,
                case_id,
                number,
                action is Action.RESUME,
                requests_sent,
            )
            in_a_row, stopped = stop_rule(in_a_row, outcome.origin, outcome.complete)
        if review is not None and outcome.complete:
            try:
                results.append(options.result_file, results.result_line(review, outcome.findings))
            except OSError as exc:
                # 寫不進結果行就不再送任何請求。
                print(
                    f"graph_port: cannot write {options.result_file}: {exc.strerror}",
                    file=sys.stderr,
                )
                unwritable, succeeded = True, False
        succeeded = succeeded and outcome.complete
        _print_line(
            {
                "case": case_id,
                "run": number,
                "complete": outcome.complete,
                "origin": outcome.origin,
                "failed_lanes": outcome.failed_lanes,
                "findings": outcome.findings,
            }
        )
    return succeeded
