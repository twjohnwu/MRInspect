"""以子行程呼叫 gohelper 的 parse 與 merge。"""

import asyncio
import json
from pathlib import Path
from typing import Any

TIMEOUT_SECONDS = 30


class HelperError(Exception):
    """gohelper 本身失敗。訊息是固定文字，會進 checkpoint。"""


async def _call(helper: Path, command: str, request: dict[str, Any]) -> dict[str, Any]:
    try:
        process = await asyncio.create_subprocess_exec(
            str(helper),
            command,
            stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.DEVNULL,
        )
    except OSError:
        raise HelperError(f"gohelper {command} cannot be started") from None
    try:
        async with asyncio.timeout(TIMEOUT_SECONDS):
            # json.dumps 只用 ASCII 跳脫，單獨的 surrogate 交給 Go 解碼。
            stdout, _ = await process.communicate(json.dumps(request).encode("ascii"))
    except TimeoutError:
        raise HelperError(f"gohelper {command} timed out") from None
    finally:
        if process.returncode is None:
            process.kill()
            await process.wait()
    if process.returncode != 0:
        raise HelperError(f"gohelper {command} exited with {process.returncode}")
    try:
        return json.loads(stdout)
    except ValueError:
        raise HelperError(f"gohelper {command} did not write JSON") from None


async def parse(helper: Path, lane: str, reply: str) -> dict[str, Any]:
    return await _call(helper, "parse", {"lane": lane, "reply": reply})


async def merge(
    helper: Path, lane_order: list[str], results: list[dict[str, Any]]
) -> dict[str, Any]:
    return await _call(helper, "merge", {"lane_order": lane_order, "results": results})
