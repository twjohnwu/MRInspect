"""測試共用的設定：清掉環境變數，提供暫存的 checkpoint 檔。"""

import os
from pathlib import Path

import pytest

SDK_PREFIXES = ("OPENAI_", "ANTHROPIC_", "GOOGLE_", "GEMINI_", "LANGSMITH_", "LANGCHAIN_")


def clear_environment() -> None:
    """刪掉憑證與會改變套件行為的變數，並關掉追蹤。子行程繼承清過的環境。"""
    for name in list(os.environ):
        if name == "AI_PROVIDER_KEY" or name.startswith(SDK_PREFIXES):
            del os.environ[name]
    os.environ["LANGSMITH_TRACING"] = "false"


# 在載入測試模組之前執行，所以早於 LangGraph 與 SDK 的載入。
clear_environment()


@pytest.fixture
def checkpoint_file(tmp_path: Path) -> Path:
    """每個測試各自的 checkpoint 檔，放在 pytest 的暫存目錄。"""
    return tmp_path / "checkpoints.sqlite"
