"""圖外的迴圈：一次處理一個（題、第幾次），每次在 stdout 印一行。"""

import asyncio
import json
import sys
from collections.abc import Sequence
from dataclasses import dataclass, field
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


async def _send(
    graph: CompiledStateGraph, manifest: Manifest, options: Options, case_id: str, number: int
) -> tuple[Outcome, dict[str, Any] | None]:
    """把一次審查交給圖。第二個值是圖結束時的 state，逾時的時候是 None。"""
    initial = {
        "case": case_id,
        "run": number,
        "provider": manifest.provider,
        "model": manifest.model,
        "input": manifest.cases[case_id]["input"],
    }
    thread = checkpoints.thread_id(
        "port", manifest, case_id, number, options.attempts, options.graph_version
    )
    try:
        async with asyncio.timeout(options.review_timeout):
            state = await graph.ainvoke(
                initial, {"configurable": {"thread_id": thread}}, durability="async"
            )
    except TimeoutError:
        print(
            f"graph_port: {case_id} run {number}: review timed out after "
            f"{options.review_timeout:g} seconds",
            file=sys.stderr,
        )
        return Outcome("sent", False), None
    lane_results = state["lane_results"]
    failed = [
        {"lane": lane, "kind": lane_results[lane]["kind"]}
        for lane in manifest.enabled_lanes
        if not lane_results[lane]["ok"]
    ]
    return Outcome("sent", not failed, failed, state["findings"]), state


async def run(graph: CompiledStateGraph, manifest: Manifest, options: Options) -> bool:
    """回傳是否每一次都完成而且都存下來了。完成的一次在結果檔附加一行。"""
    stored = results.load(options.result_file)
    slots = send_order(options.case_ids, options.runs)
    unstored = sum(_slot_key(manifest, *slot) not in stored for slot in slots)
    ceiling = request_ceiling(unstored, len(manifest.enabled_lanes), options.attempts)
    print(f"graph_port: at most {ceiling} requests", file=sys.stderr, flush=True)

    in_a_row, stopped, succeeded = 0, False, True
    for case_id, number in slots:
        line = stored.get(_slot_key(manifest, case_id, number))
        if line is not None:
            outcome = Outcome("stored", True, findings=line["findings"])
        elif stopped:
            outcome = Outcome("not_run", False)
        else:
            outcome, state = await _send(graph, manifest, options, case_id, number)
            in_a_row, stopped = stop_rule(in_a_row, outcome.origin, outcome.complete)
            if outcome.complete:
                try:
                    results.append(
                        options.result_file, results.result_line(state, outcome.findings)
                    )
                except OSError as exc:
                    # 寫不進結果行就不再送任何請求。
                    print(
                        f"graph_port: cannot write {options.result_file}: {exc.strerror}",
                        file=sys.stderr,
                    )
                    stopped, succeeded = True, False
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
