"""REQ-07：合併寫完、下一個 checkpoint 還沒寫時行程被結束，下一次執行仍要人確認。

這時存下的 state 有 findings、next 是空的、沒有中斷點，看起來像跑完了。用
held_saver/sitecustomize.py 讓行程停在這一刻，再以真的 SIGKILL 結束它。
"""

import os
import signal
import sqlite3
import subprocess
import time
from contextlib import closing
from pathlib import Path

from conftest import CASE_LANES, CountingProxy, FakeProviderServer, Reply
from test_checkpoint import RUN_TIMEOUT, Review, lanes_of
from test_extended_graph import HIGH, check_confirmed, extended_lines, resume
from test_parity import case_lines, finding, lane_text, plain, port_environment
from test_probe import HANG_LIMIT_SECONDS
from test_providers import PROJECT_DIR

HELD_SAVER_DIR = Path(__file__).resolve().parent / "held_saver"


def answer(case_id: str, lane: str) -> Reply:
    """每個 lane 一筆 high；行距超過 3，合併不會把它們併在一起。"""
    line = 10 + 30 * CASE_LANES.index(lane)
    text = lane_text(lane, finding(f"{lane} issue", "high", line=line))
    return plain("openai", text).http


def merge_written(file: Path) -> bool:
    """唯讀查 merge 的 writes 是否已落地；資料表還沒建好時是否。"""
    query = "SELECT COUNT(*) FROM writes WHERE channel = 'findings'"
    try:
        with closing(sqlite3.connect(f"file:{file}?mode=ro", uri=True)) as conn:
            return conn.execute(query).fetchone()[0] > 0
    except sqlite3.OperationalError:
        return False


def test_kill_after_merge_still_asks_a_human(
    fake_server: FakeProviderServer,
    counting_proxy: CountingProxy,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    review = Review(fake_server, gohelper, tmp_path, (HIGH,))
    runs_dir = tmp_path / "runs"
    marker = tmp_path / "put-held"
    options = ("--graph", "extended")

    identify = review.serve("openai", answer)
    first = subprocess.Popen(
        review.command(runs_dir, *options),
        cwd=PROJECT_DIR,
        env={
            **port_environment(tmp_path),
            "PYTHONPATH": str(HELD_SAVER_DIR),
            "HELD_PUT_MARKER": str(marker),
        },
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    try:
        deadline = time.monotonic() + min(RUN_TIMEOUT, HANG_LIMIT_SECONDS)
        while not (marker.exists() and merge_written(runs_dir / "checkpoints.sqlite")):
            assert first.poll() is None, f"行程在停住之前就結束了：{first.returncode}"
            assert time.monotonic() < deadline, "等不到 merge 的 writes 落地"
            time.sleep(0.02)
        os.kill(first.pid, signal.SIGKILL)
        assert first.wait(timeout=RUN_TIMEOUT) == -signal.SIGKILL
    finally:
        first.kill()
        first.wait()
    assert [identify(request) for request in fake_server.requests] == lanes_of(HIGH)
    assert extended_lines(runs_dir) == []

    again = review.run(runs_dir, *options, "--case", HIGH, answer=answer)
    assert again.requests == [], f"不應有新的請求：{again.requests}"
    assert again.returncode == 3, f"應停下來等人確認，實際 {again.returncode}：{again.stderr!r}"
    [line] = case_lines(subprocess.CompletedProcess([], again.returncode, again.stdout))
    waiting = line["waiting"]
    assert [item["id"] for item in waiting["high"]] == [0, 1, 2], f"清單：{waiting}"
    assert extended_lines(runs_dir) == [], "沒有人確認不應存檔"

    thread = waiting["thread_id"]
    completed = resume(tmp_path, counting_proxy, runs_dir, thread, "--confirm", "1")
    check_confirmed("resume", completed, thread, [1], [0, 2])
    [stored] = extended_lines(runs_dir)
    assert stored["thread_id"] == thread
    assert [f["status"] for f in stored["findings"]] == ["unconfirmed", "confirmed", "unconfirmed"]
    assert counting_proxy.connections() == 0
    assert len(fake_server.requests) == len(CASE_LANES)
