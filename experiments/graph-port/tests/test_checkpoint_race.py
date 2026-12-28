"""REQ-06：逾時發生在圖等背景寫入的時候，checkpoint 也要刪乾淨。

圖跑完最後一個節點之後還會等背景的 checkpoint 寫入。時限落在這段時間時，LangGraph
取消的是「等待」，寫入本身還在跑；刪除之後才落地的寫入會讓下一次執行沿用這次的結果。
這裡用 slow_saver/sitecustomize.py 把每次寫入延後，讓時限一定落在這段時間。
"""

import subprocess
from pathlib import Path

from conftest import FakeProviderServer
from test_checkpoint import RUN_TIMEOUT, Review, checkpoint_rows, lanes_of, statuses
from test_parity import graph_lines, port_environment
from test_providers import PROJECT_DIR

SLOW_SAVER_DIR = Path(__file__).resolve().parent / "slow_saver"
CASE_IDS = ("case-1", "case-2", "case-3")
# 一次審查依序寫 3 個 checkpoint，每個延後這麼久，全部寫完要 3 倍的時間；
# 圖本身遠比時限快，所以時限落在圖跑完之後、寫完之前。
PUT_DELAY = 1.0
REVIEW_TIMEOUT = 2.0


def test_timed_out_review_leaves_no_checkpoint(
    fake_server: FakeProviderServer, gohelper: Path, tmp_path: Path
) -> None:
    review = Review(fake_server, gohelper, tmp_path, CASE_IDS)
    runs_dir = tmp_path / "runs"
    merged_log = tmp_path / "merged-puts.log"
    every_lane = [request for case_id in CASE_IDS for request in lanes_of(case_id)]

    identify = review.serve("openai", None)
    first = subprocess.run(
        review.command(runs_dir, "--review-timeout", str(REVIEW_TIMEOUT)),
        cwd=PROJECT_DIR,
        env={
            **port_environment(tmp_path),
            "PYTHONPATH": str(SLOW_SAVER_DIR),
            "SLOW_PUT_SECONDS": str(PUT_DELAY),
            "SLOW_PUT_LOG": str(merged_log),
        },
        capture_output=True,
        timeout=RUN_TIMEOUT,
    )
    stderr = first.stderr.decode(errors="replace")
    assert [identify(request) for request in fake_server.requests] == every_lane, stderr
    assert stderr.count("review timed out") == len(CASE_IDS), f"每一題都應逾時：{stderr!r}"
    assert first.returncode != 0
    assert graph_lines(runs_dir) == [], "逾時的審查不應有結果行"
    # 下一次執行之前先記下。
    left = checkpoint_rows(runs_dir / "checkpoints.sqlite")

    second = review.run(runs_dir)
    assert second.requests == every_lane, (
        f"逾時的審查應從頭送每個 lane，實際是 {second.requests}；{statuses(second)}"
    )
    assert statuses(second) == [(case_id, "sent", True) for case_id in CASE_IDS]
    assert second.returncode == 0, second.stderr
    assert left == {"checkpoints": 0, "writes": 0}, f"第一次結束後還有 {left}"
    # 確認時限真的落在圖跑完之後：每一題 merge 後的 checkpoint 都寫過了。
    merged = [thread.split(":")[1] for thread in merged_log.read_text().splitlines()]
    assert merged == list(CASE_IDS), f"時限沒有落在等寫入的時候：{merged}"
