"""時鐘與請求間隔（REQ-05）。"""

import asyncio
import math
import time
from pathlib import Path
from typing import Protocol


class ClockError(Exception):
    """測試用的時鐘檔讀寫失敗。訊息是固定文字，會進 checkpoint。"""


class Clock(Protocol):
    def now(self) -> float: ...

    async def sleep(self, seconds: float) -> None: ...


class MonotonicClock:
    def now(self) -> float:
        return time.monotonic()

    async def sleep(self, seconds: float) -> None:
        await asyncio.sleep(seconds)


class FileClock:
    """測試用：時間是檔案裡的秒數，等待就是把秒數加進檔案後立刻返回。"""

    def __init__(self, file: Path) -> None:
        self._file = file

    def now(self) -> float:
        try:
            seconds = float(self._file.read_text(encoding="ascii"))
        except (OSError, ValueError):
            raise ClockError("the test clock file cannot be read") from None
        if not math.isfinite(seconds):
            raise ClockError("the test clock file does not hold a finite number")
        return seconds

    async def sleep(self, seconds: float) -> None:
        later = self.now() + seconds
        try:
            self._file.write_text(repr(later), encoding="ascii")
        except OSError:
            raise ClockError("the test clock file cannot be written") from None


class Pacer:
    """任兩個請求的開始時間至少隔 interval 秒，第一個不等。

    整個行程一個，呼叫端一次只能有一個（lane 的鎖保證）。
    """

    def __init__(self, interval: float, clock: Clock) -> None:
        self._interval = interval
        self._clock = clock
        self._last: float | None = None  # 上一個請求的開始時間

    async def wait(self) -> None:
        """返回後要立刻送出請求。"""
        if self._last is not None:
            left = self._interval - (self._clock.now() - self._last)
            if left > 0:
                await self._clock.sleep(left)
        self._last = self._clock.now()
