"""在載入 LangGraph 與 SDK 之前整理自己行程的環境變數（REQ-04）。只引用標準庫。"""

import os

SDK_PREFIXES = ("OPENAI_", "ANTHROPIC_", "GOOGLE_", "GEMINI_", "LANGSMITH_", "LANGCHAIN_")


def take_key() -> str:
    """取出 key 並刪掉它與 SDK 會讀的變數，再關掉追蹤。沒有 key 時回傳空字串。"""
    key = os.environ.pop("AI_PROVIDER_KEY", "")
    for name in list(os.environ):
        if name.startswith(SDK_PREFIXES):
            del os.environ[name]
    os.environ["LANGSMITH_TRACING"] = "false"
    return key
