"""延伸圖（REQ-07）：有 high finding 就停下來印清單，由人在另一個行程確認。"""

from pathlib import Path
from typing import Any

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.graph import END
from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Command, interrupt

from graph_port import checkpoints, results, runner
from graph_port.graph import Deps, ReviewState, review_graph

# 印給人看的清單裡，每個欄位的字元上限。
FIELD_LIMIT = 500
_CUT_FIELDS = ("file", "title", "rationale")


class ResumeError(Exception):
    """resume 被拒絕，或確認的結果寫不進檔案。"""


class ExtendedState(ReviewState, total=False):
    confirmed: list[int]  # 人確認的 id


def _high_findings(merged: list[dict]) -> list[dict[str, Any]]:
    """中斷的內容：全部的 high finding，全文。"""
    return [
        {
            "id": position,
            "file": merged[position].get("file"),
            "line": merged[position].get("line"),
            "title": merged[position]["title"],
            "rationale": merged[position]["rationale"],
        }
        for position in results.high_ids(merged)
    ]


def _cut(finding: dict[str, Any]) -> dict[str, Any]:
    """超過上限的欄位截斷，欄位名稱記在 truncated。"""
    long = [name for name in _CUT_FIELDS if len(finding[name] or "") > FIELD_LIMIT]
    return {**finding, **{name: finding[name][:FIELD_LIMIT] for name in long}, "truncated": long}


def _waiting(thread: str, review: dict[str, Any]) -> dict[str, Any]:
    return {"thread_id": thread, "high": [_cut(f) for f in _high_findings(review["merged"])]}


def _needs_confirm(state: ExtendedState) -> bool:
    """每個 lane 都成功而且有 high，才需要人確認。"""
    lanes = state["lane_results"].values()
    return all(lane["ok"] for lane in lanes) and bool(results.high_ids(state["merged"]))


def _unconfirmed(values: dict[str, Any]) -> bool:
    """合併寫完、confirm 還沒跑完：next 可能是空的，仍算跑到一半。"""
    return _needs_confirm(values) and "confirmed" not in values


def _after_merge(state: ExtendedState) -> str:
    return "confirm" if _needs_confirm(state) else END


def _confirm(state: ExtendedState) -> dict[str, Any]:
    # 續跑時這個節點從頭執行，interrupt() 之前只能讀 state。
    answer = interrupt({"high": _high_findings(state["merged"])})
    return {"confirmed": answer["confirmed"]}


def build_graph(saver: BaseCheckpointSaver, deps: Deps | None) -> CompiledStateGraph:
    graph = review_graph(ExtendedState, deps)
    graph.add_node("confirm", _confirm)
    graph.add_conditional_edges("merge", _after_merge, ["confirm", END])
    graph.add_edge("confirm", END)
    return graph.compile(checkpointer=saver)


def flow(runs_dir: Path) -> runner.Flow:
    return runner.Flow(
        graph="extended",
        result_file=results.extended_file(runs_dir),
        load=results.load_extended,
        slot=lambda manifest, case_id, number, thread: thread,
        line=lambda thread, review, findings: results.extended_line(thread, review),
        unfinished=_unconfirmed,
        waiting=_waiting,
    )


def _confirmed_ids(text: str, high: list[int]) -> list[int]:
    """--confirm 的值：逗號分開的 id，空字串是一個都不確認。"""
    if not text.strip():
        return []
    listed = {str(position): position for position in high}
    chosen = set()
    for part in text.split(","):
        if part.strip() not in listed:
            raise ResumeError(f"{ascii(part.strip())} is not an id in the list")
        chosen.add(listed[part.strip()])
    return sorted(chosen)


async def resume(
    graph: CompiledStateGraph, thread: str, confirm: str, result_file: Path
) -> dict[str, Any]:
    """接著跑停在中斷點的審查並附加一行，回傳要印的摘要。

    檢查都通過才送 Command，所以被拒絕時 checkpoint 不變。
    """
    saved = await checkpoints.read(graph, thread, _unconfirmed)
    if saved.state is not checkpoints.State.INTERRUPTED:
        raise ResumeError(f"thread {ascii(thread)} is not waiting for confirmation")
    high = results.high_ids(saved.values["merged"])
    confirmed = _confirmed_ids(confirm, high)
    review = await graph.ainvoke(
        # 值包成 dict：空陣列本身可能被當成沒有給值。
        Command(resume={"confirmed": confirmed}),
        checkpoints.config(thread),
        durability="async",
    )
    line = results.extended_line(thread, review)
    try:
        results.append(result_file, line)
    except OSError as exc:
        raise ResumeError(f"cannot write {result_file}: {exc.strerror}") from None
    return {
        "thread_id": thread,
        "case": review["case"],
        "run": review["run"],
        # 取自存下的那一行，不是 --confirm：同時的另一個 resume 可能讓圖拿到別的值。
        "confirmed": [f["id"] for f in line["findings"] if f["status"] == "confirmed"],
        "unconfirmed": [f["id"] for f in line["findings"] if f["status"] == "unconfirmed"],
    }
