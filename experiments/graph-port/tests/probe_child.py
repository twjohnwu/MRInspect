"""試驗用的子行程：python probe_child.py <lanes|interrupt> <checkpoint 檔> <thread_id>。

lanes：每個 lane 先取得同一個 asyncio.Lock，在 stdout 印一行事件，再等 stdin 的一行才完成。
interrupt：lane 立刻完成，跑到中斷點就正常結束。
"""

import asyncio
import json
import sys
from typing import Any

from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

from probe_graph import INITIAL_STATE, build_graph, confirm, lane_result, thread


def emit(event: str, lane: str) -> None:
    print(json.dumps([event, lane]), flush=True)


async def main(mode: str, checkpoint_file: str, thread_id: str) -> None:
    lock = asyncio.Lock()

    async def gated_lane(payload: dict[str, Any]) -> dict[str, Any]:
        async with lock:
            emit("start", payload["lane"])
            # 讀到 EOF 表示測試行程已經不在，不能當成放行。
            if not await asyncio.to_thread(sys.stdin.readline):
                raise RuntimeError("stdin closed")
            emit("end", payload["lane"])
            return lane_result(payload["lane"])

    async def instant_lane(payload: dict[str, Any]) -> dict[str, Any]:
        return lane_result(payload["lane"])

    async with AsyncSqliteSaver.from_conn_string(checkpoint_file) as saver:
        if mode == "lanes":
            graph = build_graph(saver, gated_lane)
        else:
            graph = build_graph(saver, instant_lane, confirm=confirm)
        await graph.ainvoke(INITIAL_STATE, thread(thread_id), durability="async")


if __name__ == "__main__":
    asyncio.run(main(*sys.argv[1:]))
