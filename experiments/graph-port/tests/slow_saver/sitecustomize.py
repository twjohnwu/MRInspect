"""只給 test_checkpoint_race.py：這個目錄放進 PYTHONPATH 時，Python 啟動就把 saver 的寫入延後。

延後的是存 checkpoint 的 aput，不改它寫的內容。帶 findings（merge 之後）的那一筆
寫完時，把 thread_id 記到 SLOW_PUT_LOG。
"""

import asyncio
import os

from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

_DELAY = float(os.environ["SLOW_PUT_SECONDS"])
_LOG = os.environ["SLOW_PUT_LOG"]
_aput = AsyncSqliteSaver.aput


async def _slow_aput(self, config, checkpoint, metadata, new_versions):
    await asyncio.sleep(_DELAY)
    saved = await _aput(self, config, checkpoint, metadata, new_versions)
    if "findings" in checkpoint["channel_values"]:
        with open(_LOG, "a", encoding="utf-8") as log:
            log.write(config["configurable"]["thread_id"] + "\n")
    return saved


AsyncSqliteSaver.aput = _slow_aput
