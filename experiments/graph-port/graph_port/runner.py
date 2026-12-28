"""圖外的迴圈：一次處理一個（題、第幾次），每次在 stdout 印一行。"""

import json
from pathlib import Path
from typing import Any

from langgraph.graph.state import CompiledStateGraph

from graph_port import checkpoints, results
from graph_port.manifest import Manifest


def _print_line(line: dict[str, Any]) -> None:
    # json.dumps 的 ASCII 跳脫不處理 DEL。
    print(json.dumps(line).replace("\x7f", "\\u007f"), flush=True)


async def run(graph: CompiledStateGraph, manifest: Manifest, runs: int, result_file: Path) -> bool:
    """送出順序是每一題的第 1 次，再第 2 次。回傳是否每一次都完成。

    完成的一次在 result_file 附加一行。
    """
    all_complete = True
    for number in range(1, runs + 1):
        for case_id, case in manifest.cases.items():
            initial = {
                "case": case_id,
                "run": number,
                "provider": manifest.provider,
                "model": manifest.model,
                "input": case["input"],
            }
            thread = checkpoints.thread_id("port", manifest, case_id, number, attempts=1)
            state = await graph.ainvoke(
                initial, {"configurable": {"thread_id": thread}}, durability="async"
            )
            lane_results = state["lane_results"]
            failed = [
                {"lane": lane, "kind": lane_results[lane]["kind"]}
                for lane in manifest.enabled_lanes
                if not lane_results[lane]["ok"]
            ]
            all_complete = all_complete and not failed
            if not failed:
                results.append(result_file, results.result_line(state, state["findings"]))
            _print_line(
                {
                    "case": case_id,
                    "run": number,
                    "complete": not failed,
                    "origin": "sent",
                    "failed_lanes": failed,
                    "findings": state["findings"],
                }
            )
    return all_complete
