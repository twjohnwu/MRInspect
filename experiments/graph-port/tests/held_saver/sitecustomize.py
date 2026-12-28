"""只給 test_extended_kill.py：這個目錄放進 PYTHONPATH 時，merge 之後的 checkpoint 不會寫出去。

帶 findings 的那一筆 aput 停在原本的寫入之前，並建立 HELD_PUT_MARKER；merge 的 writes
照常落地，行程停在這裡等測試強制結束。
"""

import asyncio
import os
from pathlib import Path

from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

_MARKER = Path(os.environ["HELD_PUT_MARKER"])
_aput = AsyncSqliteSaver.aput


async def _held_aput(self, config, checkpoint, metadata, new_versions):
    if "findings" in checkpoint["channel_values"]:
        _MARKER.touch()
        await asyncio.Event().wait()
    return await _aput(self, config, checkpoint, metadata, new_versions)


AsyncSqliteSaver.aput = _held_aput
