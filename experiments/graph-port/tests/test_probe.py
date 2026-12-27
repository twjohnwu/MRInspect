"""試驗 LangGraph 與三個 SDK 型別的實際行為（REQ-03 / S-03）。

這裡測的是套件，不是本專案的程式。任何一個測試失敗，表示 spec 或設計依賴的行為不成立：
停下來回報，不要改預期值。
"""

import asyncio
import json
import sqlite3
import sys
from collections.abc import AsyncIterator, Awaitable
from contextlib import asynccontextmanager, closing
from pathlib import Path
from typing import Any

from anthropic.types import Message
from google.genai.types import GenerateContentResponse
from langchain_core.runnables import RunnableConfig
from langgraph.checkpoint.serde.jsonplus import JsonPlusSerializer
from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver
from langgraph.errors import NodeTimeoutError
from langgraph.types import Command, StateSnapshot, interrupt
from openai.types.responses import Response

from probe_graph import (
    INITIAL_STATE,
    LANES,
    ProbeState,
    build_graph,
    confirm,
    lane_payload,
    lane_result,
    thread,
)

CHILD = Path(__file__).with_name("probe_child.py")
THREAD_ID = "probe-thread"

# 只防止行為不符時卡住；正常情況等的是事件，不是時間。
HANG_LIMIT_SECONDS = 60


class LaneRecorder:
    """立刻完成的 lane 節點，記下執行過哪些 lane；fail_on 的那個 lane 丟出例外。"""

    def __init__(self, fail_on: str | None = None) -> None:
        self.calls: list[str] = []
        self.fail_on = fail_on

    async def __call__(self, payload: dict[str, Any]) -> dict[str, Any]:
        self.calls.append(payload["lane"])
        if payload["lane"] == self.fail_on:
            raise RuntimeError("lane failed")
        return lane_result(payload["lane"])


class Child:
    """執行 probe_child.py 的子行程，逐行收事件。"""

    def __init__(self, process: asyncio.subprocess.Process) -> None:
        self.process = process
        self.events: list[list[str]] = []

    async def wait_for_start(self, lane: str) -> None:
        async with asyncio.timeout(HANG_LIMIT_SECONDS):
            while ["start", lane] not in self.events:
                line = await self.process.stdout.readline()
                assert line, f"子行程在 {lane} 開始前就結束了；已收到的事件：{self.events}"
                self.events.append(json.loads(line))

    async def release_lane(self) -> None:
        self.process.stdin.write(b"\n")
        await self.process.stdin.drain()

    async def kill(self) -> int:
        self.process.kill()
        return await self.process.wait()


@asynccontextmanager
async def child_process(mode: str, checkpoint_file: Path) -> AsyncIterator[Child]:
    process = await asyncio.create_subprocess_exec(
        sys.executable,
        str(CHILD),
        mode,
        str(checkpoint_file),
        THREAD_ID,
        stdin=asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE,
    )
    try:
        yield Child(process)
    finally:
        if process.returncode is None:
            process.kill()
        await process.wait()


def saved_lanes(checkpoint_file: Path) -> list[str]:
    """用另一個唯讀連線看檔案裡已經有哪些 lane 的結果。"""
    with closing(sqlite3.connect(f"file:{checkpoint_file}?mode=ro", uri=True)) as conn:
        rows = conn.execute("SELECT type, value FROM writes WHERE channel = 'lane_results'")
        serde = JsonPlusSerializer()
        return sorted(lane for row in rows for lane in serde.loads_typed(row))


async def wait_until_saved(checkpoint_file: Path, lanes: list[str], row: str) -> None:
    """等背景寫入落地。呼叫時下一個 lane 正停在 stdin，所以這段時間它一直在執行中。"""
    try:
        async with asyncio.timeout(HANG_LIMIT_SECONDS):
            while saved_lanes(checkpoint_file) != sorted(lanes):
                await asyncio.sleep(0.01)
    except TimeoutError:
        raise AssertionError(
            f"{row}：下一個 lane 執行中，檔案裡應有 {sorted(lanes)}，"
            f"實際是 {saved_lanes(checkpoint_file)}"
        ) from None


def row_counts(checkpoint_file: Path, thread_id: str) -> dict[str, int]:
    with closing(sqlite3.connect(f"file:{checkpoint_file}?mode=ro", uri=True)) as conn:
        return {
            table: conn.execute(
                f"SELECT count(*) FROM {table} WHERE thread_id = ?", (thread_id,)
            ).fetchone()[0]
            for table in ("checkpoints", "writes")
        }


def classify(state: StateSnapshot) -> str:
    """design-be.md「checkpointer」的判斷表。"""
    if state.created_at is None:
        return "none"
    if state.interrupts:
        return "interrupted"
    return "partial" if state.next else "finished"


async def raised_by(awaitable: Awaitable[Any]) -> Exception | None:
    try:
        async with asyncio.timeout(HANG_LIMIT_SECONDS):
            await awaitable
    except Exception as exc:
        return exc
    return None


async def let_others_run() -> None:
    """讓出事件迴圈很多輪，給其他工作插隊的機會。"""
    for _ in range(50):
        await asyncio.sleep(0)


# spec.md S-03 表格的 7 列


async def test_row1_killed_process_keeps_finished_lane(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 1 列：行程被強制結束後，完成的 lane 還在，續跑只跑沒完成的。"""
    row = "S-03 第 1 列（強制結束後保留完成的 lane）"
    first, second, third = LANES

    async with child_process("lanes", checkpoint_file) as child:
        await child.wait_for_start(first)
        await child.release_lane()
        await child.wait_for_start(second)
        await wait_until_saved(checkpoint_file, [first], row)
        exit_code = await child.kill()
    assert exit_code == -9, f"{row}：子行程應被 SIGKILL 結束，實際 exit code {exit_code}"

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        lane = LaneRecorder()
        graph = build_graph(saver, lane)
        state = await graph.aget_state(thread(THREAD_ID))
        kept = saved_lanes(checkpoint_file)
        result = await graph.ainvoke(None, thread(THREAD_ID), durability="async")

    assert kept == [first], f"{row}：重開檔案後應只有 {first} 的結果，實際是 {kept}"
    assert classify(state) == "partial", f"{row}：應是跑到一半，實際是 {classify(state)}"
    assert lane.calls == [second, third], f"{row}：續跑應只跑沒完成的 lane，實際跑了 {lane.calls}"
    assert result["merged"] == sorted(LANES), f"{row}：合併應看到三個 lane，實際是 {result}"


async def test_row2_state_tells_four_situations_apart(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 2 列：aget_state 分辨四種狀態；已結束的以 None 再呼叫不執行節點。"""
    row = "S-03 第 2 列（aget_state 分辨四種狀態）"
    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        lane = LaneRecorder()
        port = build_graph(saver, lane)
        failing = build_graph(saver, LaneRecorder(fail_on=LANES[-1]))
        extended = build_graph(saver, LaneRecorder(), confirm=confirm)

        await raised_by(failing.ainvoke(INITIAL_STATE, thread("partial"), durability="async"))
        await extended.ainvoke(INITIAL_STATE, thread("interrupted"), durability="async")
        await port.ainvoke(INITIAL_STATE, thread("finished"), durability="async")

        situations = {
            "none": classify(await port.aget_state(thread("none"))),
            "partial": classify(await failing.aget_state(thread("partial"))),
            "interrupted": classify(await extended.aget_state(thread("interrupted"))),
            "finished": classify(await port.aget_state(thread("finished"))),
        }
        assert situations == {name: name for name in situations}, f"{row}：實際是 {situations}"

        before = (row_counts(checkpoint_file, "finished"), list(lane.calls))
        chunks = [
            chunk
            async for chunk in port.astream(None, thread("finished"), stream_mode="updates")
        ]
        after = (row_counts(checkpoint_file, "finished"), list(lane.calls))

    assert chunks == [], f"{row}：已結束的以 None 再呼叫不應執行節點，實際執行了 {chunks}"
    assert after == before, f"{row}：已結束的以 None 再呼叫後，由 {before} 變成 {after}"


async def test_row3_delete_thread_removes_every_checkpoint(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 3 列：adelete_thread 刪掉一個 thread_id 的全部 checkpoint。"""
    row = "S-03 第 3 列（adelete_thread）"
    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        graph = build_graph(saver, LaneRecorder())
        await graph.ainvoke(INITIAL_STATE, thread("deleted"), durability="async")
        await graph.ainvoke(INITIAL_STATE, thread("kept"), durability="async")
        before = {name: row_counts(checkpoint_file, name) for name in ("deleted", "kept")}
        assert all(before["deleted"].values()), f"{row}：刪除前兩個表都應有資料，實際是 {before}"

        await saver.adelete_thread("deleted")

        after = {name: row_counts(checkpoint_file, name) for name in ("deleted", "kept")}
        state = await graph.aget_state(thread("deleted"))

    assert after["deleted"] == {"checkpoints": 0, "writes": 0}, f"{row}：刪除後還有 {after}"
    assert classify(state) == "none", f"{row}：刪除後應讀不到，實際是 {state}"
    assert after["kept"] == before["kept"], f"{row}：另一個 thread_id 不應改變，實際是 {after}"


async def test_row4_interrupted_node_restarts_from_the_top(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 4 列：續跑時，呼叫 interrupt() 的節點從頭執行。"""
    row = "S-03 第 4 列（interrupt 的節點從頭執行）"
    steps: list[str] = []

    def recording_confirm(state: ProbeState) -> dict[str, Any]:
        steps.append("before interrupt")
        answer = interrupt("confirm")
        steps.append("after interrupt")
        return {"confirmed": answer}

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        lane = LaneRecorder()
        graph = build_graph(saver, lane, confirm=recording_confirm)
        await graph.ainvoke(INITIAL_STATE, thread(THREAD_ID), durability="async")
        assert steps == ["before interrupt"], f"{row}：第一次應停在 interrupt()，實際是 {steps}"
        await graph.ainvoke(Command(resume="yes"), thread(THREAD_ID), durability="async")

    assert steps == ["before interrupt", "before interrupt", "after interrupt"], (
        f"{row}：續跑應從節點開頭執行，實際是 {steps}"
    )
    assert lane.calls == list(LANES), f"{row}：續跑不應重跑 lane，實際跑了 {lane.calls}"


async def test_row5_node_timeout_is_not_builtin_timeout_error(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 5 列：節點逾時是 NodeTimeoutError，不是內建 TimeoutError 的子類別。"""
    row = "S-03 第 5 列（NodeTimeoutError）"

    async def endless_lane(payload: dict[str, Any]) -> dict[str, Any]:
        await asyncio.Event().wait()
        return lane_result(payload["lane"])

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        graph = build_graph(saver, endless_lane, lane_timeout=0.05)
        exc = await raised_by(graph.ainvoke(INITIAL_STATE, thread(THREAD_ID), durability="async"))

    assert type(exc) is NodeTimeoutError, f"{row}：實際丟出 {exc!r}"
    assert not isinstance(exc, TimeoutError), f"{row}：它是內建 TimeoutError 的子類別"


async def test_row6_max_concurrency_one_runs_lanes_in_send_order(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 第 6 列：max_concurrency 是 1 時一次一個 lane，而且依 Send 的順序。"""
    row = "S-03 第 6 列（max_concurrency 是 1）"

    async def run_lanes(limit: dict[str, int], thread_id: str) -> tuple[list[str], int]:
        order: list[str] = []
        running: set[str] = set()
        most = 0

        async def lane(payload: dict[str, Any]) -> dict[str, Any]:
            nonlocal most
            order.append(payload["lane"])
            running.add(payload["lane"])
            most = max(most, len(running))
            await let_others_run()
            running.remove(payload["lane"])
            return lane_result(payload["lane"])

        graph = build_graph(saver, lane)
        await graph.ainvoke(INITIAL_STATE, {**thread(thread_id), **limit}, durability="async")
        return order, most

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        _, most_without_limit = await run_lanes({}, "without-limit")
        order, most = await run_lanes({"max_concurrency": 1}, "with-limit")

    # 對照組：不設上限時三個 lane 會重疊，證明下面的量法分得出來。
    assert most_without_limit == len(LANES), f"{row}：對照組同時執行數是 {most_without_limit}"
    assert most == 1, f"{row}：同時執行的 lane 最多應是 1 個，實際是 {most}"
    assert order == list(LANES), f"{row}：應依 Send 的順序 {LANES}，實際是 {order}"


def test_row7_usage_field_names() -> None:
    """REQ-03 / S-03 第 7 列：三個 SDK 的用量欄位名稱，與原始回應裡的欄位名稱。"""
    row = "S-03 第 7 列（用量欄位）"
    openai_reply = """{"id": "r", "object": "response", "created_at": 0, "model": "m",
        "output": [], "tools": [], "tool_choice": "auto", "parallel_tool_calls": false,
        "usage": {"input_tokens": 11, "output_tokens": 7, "total_tokens": 18,
            "input_tokens_details": {"cached_tokens": 0, "cache_write_tokens": 0},
            "output_tokens_details": {"reasoning_tokens": 0}}}"""
    anthropic_reply = """{"id": "m", "type": "message", "role": "assistant", "model": "m",
        "content": [], "stop_reason": "end_turn", "stop_sequence": null,
        "usage": {"input_tokens": 11, "output_tokens": 7}}"""
    gemini_reply = """{"candidates": [], "usageMetadata": {"promptTokenCount": 11,
        "candidatesTokenCount": 7, "thoughtsTokenCount": 5}}"""

    openai_usage = Response.model_validate_json(openai_reply).usage
    anthropic_usage = Message.model_validate_json(anthropic_reply).usage
    gemini_usage = GenerateContentResponse.model_validate_json(gemini_reply).usage_metadata

    for name, usage in (("openai", openai_usage), ("anthropic", anthropic_usage)):
        # SDK 的模型接受未知欄位，所以另外確認欄位有宣告。
        declared = {"input_tokens", "output_tokens"} <= type(usage).model_fields.keys()
        assert declared, f"{row}：{name} 的型別沒有宣告這兩個欄位"
        actual = (usage.input_tokens, usage.output_tokens)
        assert actual == (11, 7), f"{row}：{name} 讀到 {actual}"

    actual = (
        gemini_usage.prompt_token_count,
        gemini_usage.candidates_token_count,
        gemini_usage.thoughts_token_count,
    )
    assert actual == (11, 7, 5), f"{row}：gemini 讀到 {actual}"

    fields = type(gemini_usage).model_fields
    aliases = {
        "usage_metadata": GenerateContentResponse.model_fields["usage_metadata"].alias,
        **{
            name: fields[name].alias
            for name in ("prompt_token_count", "candidates_token_count", "thoughts_token_count")
        },
    }
    assert aliases == {
        "usage_metadata": "usageMetadata",
        "prompt_token_count": "promptTokenCount",
        "candidates_token_count": "candidatesTokenCount",
        "thoughts_token_count": "thoughtsTokenCount",
    }, f"{row}：gemini 原始回應的欄位名稱是 {aliases}"


# design-be.md「未執行、需在實作機確認」標「試驗」、由這個檔負責的 5 列


async def test_design_outer_timeout_waits_for_background_writes(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 設計列「外層的 asyncio.timeout」：ainvoke 等背景寫入做完才返回。"""
    row = "設計列（外層 asyncio.timeout 等背景寫入）"
    order: list[str] = []
    write_started, write_released = asyncio.Event(), asyncio.Event()
    lane_waiting, lane_cancelled = asyncio.Event(), asyncio.Event()

    class HeldSaver(AsyncSqliteSaver):
        """lane 結果的寫入停住，等測試放行才真的寫。"""

        async def aput_writes(self, config, writes, task_id, task_path="") -> None:
            if any(channel == "lane_results" for channel, _ in writes):
                write_started.set()
                await write_released.wait()
                await super().aput_writes(config, writes, task_id, task_path)
                order.append("write done")
            else:
                await super().aput_writes(config, writes, task_id, task_path)

    async def lane(payload: dict[str, Any]) -> dict[str, Any]:
        if payload["lane"] == LANES[0]:
            return lane_result(payload["lane"])
        try:
            lane_waiting.set()
            await asyncio.Event().wait()
        finally:
            lane_cancelled.set()

    async with HeldSaver.from_conn_string(str(checkpoint_file)) as saver:
        graph = build_graph(saver, lane)
        limit = asyncio.timeout(None)

        async def review() -> None:
            try:
                async with limit:
                    await graph.ainvoke(INITIAL_STATE, thread(THREAD_ID), durability="async")
            finally:
                order.append("ainvoke returned")

        async with asyncio.timeout(HANG_LIMIT_SECONDS):
            task = asyncio.create_task(review())
            await write_started.wait()
            await lane_waiting.wait()
            limit.reschedule(asyncio.get_running_loop().time())
            await lane_cancelled.wait()
            await let_others_run()
            write_released.set()
            exc = await raised_by(task)

        left_over = asyncio.all_tasks() - {asyncio.current_task()}
        kept = saved_lanes(checkpoint_file)
        await saver.adelete_thread(THREAD_ID)
        await let_others_run()
        after_delete = row_counts(checkpoint_file, THREAD_ID)

    assert order == ["write done", "ainvoke returned"], f"{row}：實際順序是 {order}"
    assert type(exc) is TimeoutError, f"{row}：應丟出內建 TimeoutError，實際是 {exc!r}"
    assert kept == [LANES[0]], f"{row}：返回時檔案裡應有完成的 lane，實際是 {kept}"
    assert not left_over, f"{row}：返回後還有背景工作 {left_over}"
    assert after_delete == {"checkpoints": 0, "writes": 0}, f"{row}：刪除後還有 {after_delete}"


async def test_design_shared_lock_saves_each_lane_before_the_next_ends(
    checkpoint_file: Path,
) -> None:
    """REQ-03 / S-03 設計列「同一個 asyncio.Lock」：依 Send 的順序一次一個，前面的已寫進檔案。"""
    row = "設計列（同一個 asyncio.Lock）"
    first, second, third = LANES

    async with child_process("lanes", checkpoint_file) as child:
        await child.wait_for_start(first)
        await child.release_lane()
        await child.wait_for_start(second)
        await wait_until_saved(checkpoint_file, [first], row)
        await child.release_lane()
        await child.wait_for_start(third)
        await wait_until_saved(checkpoint_file, [first, second], row)
        exit_code = await child.kill()
    assert exit_code == -9, f"{row}：子行程應被 SIGKILL 結束，實際 exit code {exit_code}"
    assert child.events == [
        ["start", first],
        ["end", first],
        ["start", second],
        ["end", second],
        ["start", third],
    ], f"{row}：應依 Send 的順序一次一個，實際是 {child.events}"

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        lane = LaneRecorder()
        await build_graph(saver, lane).ainvoke(None, thread(THREAD_ID), durability="async")
    assert lane.calls == [third], f"{row}：續跑應只跑第三個 lane，實際跑了 {lane.calls}"


async def test_design_send_node_gets_payload_and_thread_id(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 設計列「用 Send 啟動的節點」：只收到 payload，讀得到 config 的 thread_id。"""
    row = "設計列（Send 的節點只收到 payload）"
    received: list[tuple[dict[str, Any], str]] = []

    async def lane(payload: dict[str, Any], config: RunnableConfig) -> dict[str, Any]:
        received.append((payload, config["configurable"]["thread_id"]))
        return lane_result(payload["lane"])

    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        graph = build_graph(saver, lane)
        await graph.ainvoke(INITIAL_STATE, thread(THREAD_ID), durability="async")

    received.sort(key=lambda item: LANES.index(item[0]["lane"]))
    assert received == [(lane_payload(lane), THREAD_ID) for lane in LANES], (
        f"{row}：節點收到 {received}"
    )


async def test_design_node_error_keeps_finished_lanes(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 設計列「節點丟出例外後」：完成的 lane 仍在 checkpoint，以 None 可以續跑。"""
    row = "設計列（節點丟出例外後續跑）"
    *finished, failed = LANES
    async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
        failing = build_graph(saver, LaneRecorder(fail_on=failed))
        exc = await raised_by(failing.ainvoke(INITIAL_STATE, thread(THREAD_ID), durability="async"))
        kept = saved_lanes(checkpoint_file)

        lane = LaneRecorder()
        result = await build_graph(saver, lane).ainvoke(
            None, thread(THREAD_ID), durability="async"
        )

    assert type(exc) is RuntimeError, f"{row}：應原樣丟出節點的例外，實際是 {exc!r}"
    assert kept == sorted(finished), f"{row}：檔案裡應有 {sorted(finished)}，實際是 {kept}"
    assert lane.calls == [failed], f"{row}：續跑應只跑失敗的 lane，實際跑了 {lane.calls}"
    assert result["merged"] == sorted(LANES), f"{row}：合併應看到三個 lane，實際是 {result}"


async def test_design_other_process_resumes_with_empty_list(checkpoint_file: Path) -> None:
    """REQ-03 / S-03 設計列「在另一個行程以 Command(resume=…) 接續」：空陣列也算有給值。"""
    row = "設計列（另一個行程以空陣列接續）"
    async with child_process("interrupt", checkpoint_file) as child:
        async with asyncio.timeout(HANG_LIMIT_SECONDS):
            exit_code = await child.process.wait()
    assert exit_code == 0, f"{row}：子行程應正常結束，實際 exit code {exit_code}"

    # 設計用的是物件裡的空陣列；裸的空陣列一起試，用同一個中斷點的副本。
    for name, answer in (("object", {"confirmed": []}), ("bare", [])):
        copy = checkpoint_file.with_name(f"{name}.sqlite")
        with (
            closing(sqlite3.connect(checkpoint_file)) as source,
            closing(sqlite3.connect(copy)) as target,
        ):
            source.backup(target)
        async with AsyncSqliteSaver.from_conn_string(str(copy)) as saver:
            lane = LaneRecorder()
            graph = build_graph(saver, lane, confirm=confirm)
            before = classify(await graph.aget_state(thread(THREAD_ID)))
            result = await graph.ainvoke(
                Command(resume=answer), thread(THREAD_ID), durability="async"
            )
            after = classify(await graph.aget_state(thread(THREAD_ID)))

        assert before == "interrupted", f"{row}：接續前應停在中斷點，實際是 {before}"
        assert after == "finished", f"{row}：以 {answer} 接續後應已結束，實際是 {after}"
        assert result["confirmed"] == answer, f"{row}：節點應拿到 {answer}，實際是 {result}"
        assert lane.calls == [], f"{row}：接續不應重跑 lane，實際跑了 {lane.calls}"
