"""圖外的迴圈：一次處理一個（題、第幾次），每次在 stdout 印一行。"""

import asyncio
import json
import sys
from collections.abc import Callable, Hashable, Sequence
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
class Flow:
    """移植圖與延伸圖在圖外迴圈裡不同的地方。"""

    graph: str  # thread_id 開頭的圖名稱
    result_file: Path
    load: Callable[[Path], dict[Any, dict[str, Any]]]
    # 在 load 的結果裡找這一次的鍵。(manifest, 題, 次, thread_id)
    slot: Callable[[Manifest, str, int, str], Hashable]
    # 要附加的一行。(thread_id, graph state, gohelper 的 findings)
    line: Callable[[str, dict[str, Any], list[dict]], dict[str, Any]]
    # 只有延伸圖：合併之後的節點還沒跑完的 state，以及停在中斷點時要印的清單。
    unfinished: checkpoints.Unfinished | None = None
    waiting: Callable[[str, dict[str, Any]], dict[str, Any]] | None = None


@dataclass(frozen=True)
class Options:
    """一個指令的執行設定。"""

    case_ids: list[str]  # 依 manifest 的順序
    runs: int
    attempts: int
    review_timeout: float  # 秒，以實際時間計
    graph_version: int
    flow: Flow


@dataclass(frozen=True)
class Outcome:
    """stdout 一行裡，題與次以外的欄位。"""

    origin: str  # "sent"、"stored"、"checkpoint" 或 "not_run"
    complete: bool
    failed_lanes: list[dict[str, str]] = field(default_factory=list)
    findings: list[dict] = field(default_factory=list)
    waiting: dict[str, Any] | None = None  # 停在中斷點時的 thread_id 與清單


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


def stop_rule(in_a_row: int, origin: str, complete: bool, waiting: bool) -> tuple[int, bool]:
    """回傳新的連續未完成次數，以及是否不再送請求。

    只有送出去的審查改變次數；停在中斷點的不算。
    """
    if origin == "sent" and not waiting:
        in_a_row = 0 if complete else in_a_row + 1
    return in_a_row, in_a_row >= STOP_AFTER_INCOMPLETE


def request_ceiling(unstored: int, lanes: int, attempts: int) -> int:
    """最多會送幾個請求：沒有結果行的次數乘以啟用的 lane 數，再乘以嘗試次數。"""
    return unstored * lanes * attempts


def _result_slot(manifest: Manifest, case_id: str, number: int, thread: str) -> results.Key:
    """移植圖的結果行不記 thread_id。"""
    case = manifest.cases[case_id]
    return results.key(manifest.provider, manifest.model, case["input"], number)


def port_flow(runs_dir: Path, attempts: int) -> Flow:
    return Flow(
        graph="port",
        result_file=results.result_file(runs_dir, attempts),
        load=results.load,
        slot=_result_slot,
        line=lambda thread, review, findings: results.result_line(review, findings),
    )


def print_line(line: dict[str, Any]) -> None:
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
    waiting = None
    if "__interrupt__" in state:
        waiting = options.flow.waiting(thread, state)
    return Outcome(origin(), not failed, failed, state["findings"], waiting), state


async def run(
    graph: CompiledStateGraph,
    manifest: Manifest,
    options: Options,
    requests_sent: Callable[[], int],
    totals: Callable[[], dict[str, Any]],
) -> int:
    """回傳 exit code。完成的一次在結果檔附加一行，停在中斷點的還不附加。

    有未完成或存不下來的是 1；否則有停在中斷點的是 3；否則 0。

    requests_sent 回傳這個行程已送出的請求數。totals 是最後一行要印的用量總計。
    """
    flow = options.flow
    stored = flow.load(flow.result_file)
    slots = []  # (題, 次, thread_id, 已有的行)
    for case_id, number in send_order(options.case_ids, options.runs):
        thread = checkpoints.thread_id(
            flow.graph, manifest, case_id, number, options.attempts, options.graph_version
        )
        line = stored.get(flow.slot(manifest, case_id, number, thread))
        slots.append((case_id, number, thread, line))
    unstored = sum(line is None for *_, line in slots)
    ceiling = request_ceiling(unstored, len(manifest.enabled_lanes), options.attempts)
    print(f"graph_port: at most {ceiling} requests", file=sys.stderr, flush=True)

    in_a_row, stopped, unwritable, succeeded, any_waiting = 0, False, False, True, False
    for case_id, number, thread, line in slots:
        saved = checkpoints.Saved(checkpoints.State.NONE, {})
        if line is None:
            saved = await checkpoints.read(graph, thread, flow.unfinished)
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
            waiting = flow.waiting(thread, saved.values)
            outcome = Outcome(
                "checkpoint", True, findings=saved.values["findings"], waiting=waiting
            )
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
            in_a_row, stopped = stop_rule(
                in_a_row, outcome.origin, outcome.complete, outcome.waiting is not None
            )
        if review is not None and outcome.complete and outcome.waiting is None:
            try:
                results.append(flow.result_file, flow.line(thread, review, outcome.findings))
            except OSError as exc:
                # 寫不進結果行就不再送任何請求。
                print(
                    f"graph_port: cannot write {flow.result_file}: {exc.strerror}",
                    file=sys.stderr,
                )
                unwritable, succeeded = True, False
        succeeded = succeeded and outcome.complete
        printed = {
            "case": case_id,
            "run": number,
            "complete": outcome.complete,
            "origin": outcome.origin,
            "failed_lanes": outcome.failed_lanes,
            "findings": outcome.findings,
        }
        if outcome.waiting is not None:
            printed["waiting"] = outcome.waiting
            any_waiting = True
        print_line(printed)
    print_line(totals())
    if not succeeded:
        return 1
    return 3 if any_waiting else 0
