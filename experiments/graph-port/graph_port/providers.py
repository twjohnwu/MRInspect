"""三個 provider 的轉接函式（REQ-04）。

每個轉接函式用該 provider 自己的 SDK 送一次請求，再從原始回應取文字與用量，
取法與 internal/ai 相同。
"""

import asyncio
import json
import re
import unicodedata
from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from typing import Any
from urllib.parse import urlsplit

from anthropic import APIStatusError, AsyncAnthropic
from google import genai
from google.genai import errors, types
from openai import AsyncOpenAI

MAX_MESSAGE_BYTES = 200
LOCAL_HOSTS = ("127.0.0.1", "::1", "localhost")


class ProviderError(Exception):
    """請求失敗。訊息已經去掉 key，只有一行，可以直接印出。"""


@dataclass(frozen=True)
class Reply:
    text: str
    input_tokens: int | None  # 回應沒有用量時是 None
    output_tokens: int | None


@dataclass(frozen=True)
class Adapter:
    """一個 provider：官方網址與送一次請求的方法。"""

    default_base_url: str
    call: Callable[..., Awaitable[Reply]]

    async def __call__(
        self,
        prompt: str,
        model: str,
        settings: dict[str, Any],
        *,
        api_key: str,
        base_url: str,
    ) -> Reply:
        """加上單次時限，並把任何例外轉成 ProviderError。取消不轉換。"""
        try:
            # HTTP client 的時限可能分段計算，這裡限制整個呼叫。
            async with asyncio.timeout(settings["timeout_ms"] / 1000):
                return await self.call(prompt, model, settings, api_key, base_url)
        except Exception as exc:
            raise _provider_error(exc, api_key) from None


def check_base_url(url: str) -> None:
    """只接受 https；主機是本機位址時也接受 http。"""
    parts = urlsplit(url)
    if parts.hostname and (
        parts.scheme == "https" or (parts.scheme == "http" and parts.hostname in LOCAL_HOSTS)
    ):
        return
    raise ValueError("the base URL must use https (http only for a local host)")


def _provider_error(exc: Exception, api_key: str) -> ProviderError:
    message = str(exc) or type(exc).__name__
    # 回應本文不是 JSON 時，SDK 的訊息只有本文，沒有狀態碼。
    status = getattr(exc, "status_code", None)
    if isinstance(status, int):
        message = f"HTTP {status}: {message}"
    # 先換掉 key 再截斷，才不會留下半截的 key。
    if api_key:
        message = message.replace(api_key, "[redacted]")
    message = re.split(r"[\r\n]", message, maxsplit=1)[0]
    message = "".join(char for char in message if unicodedata.category(char) != "Cc")
    cut = message.encode("utf-8", "replace")[:MAX_MESSAGE_BYTES]
    return ProviderError(cut.decode("utf-8", "ignore"))


def _field(value: Any, name: str, kind: type) -> Any:
    """取 JSON 物件的欄位。沒有或是 null 時回傳該型別的零值，與 Go 的解碼相同。"""
    if value is None:
        return kind()
    if not isinstance(value, dict):
        raise ValueError(f"response holds {type(value).__name__} where an object is expected")
    found = value.get(name)
    if found is None:
        return kind()
    if not isinstance(found, kind):
        raise ValueError(f"response field {name} is {type(found).__name__}")
    return found


def _reply(text: str, body: dict, key: str, input_field: str, *output_fields: str) -> Reply:
    if body.get(key) is None:
        return Reply(text, None, None)
    usage = _field(body, key, dict)
    return Reply(
        text,
        _field(usage, input_field, int),
        sum(_field(usage, name, int) for name in output_fields),
    )


def _decode(body: str) -> dict:
    decoded = json.loads(body)
    if not isinstance(decoded, dict):
        raise ValueError("response is not a JSON object")
    return decoded


async def _openai(
    prompt: str, model: str, settings: dict[str, Any], api_key: str, base_url: str
) -> Reply:
    options = {"max_output_tokens": settings["max_output_tokens"]}
    if settings["store"] is not None:
        options["store"] = settings["store"]
    async with AsyncOpenAI(
        api_key=api_key,
        base_url=base_url,
        timeout=settings["timeout_ms"] / 1000,
        max_retries=0,
    ) as client:
        raw = await client.responses.with_raw_response.create(model=model, input=prompt, **options)
    # Go 只接受 200，SDK 接受所有 2xx。
    if raw.status_code != 200:
        raise ValueError(f"HTTP {raw.status_code}")
    body = _decode(raw.content.decode("utf-8", "replace"))
    text = ""
    for item in _field(body, "output", list):
        if _field(item, "type", str) in ("", "message"):
            for content in _field(item, "content", list):
                text += _field(content, "text", str)
    if not text:
        raise ValueError("empty output in response")
    return _reply(text, body, "usage", "input_tokens", "output_tokens")


async def _anthropic(
    prompt: str, model: str, settings: dict[str, Any], api_key: str, base_url: str
) -> Reply:
    async with AsyncAnthropic(
        api_key=api_key,
        base_url=base_url,
        timeout=settings["timeout_ms"] / 1000,
        max_retries=0,
    ) as client:
        try:
            raw = await client.messages.with_raw_response.create(
                model=model,
                max_tokens=settings["max_output_tokens"],
                messages=[{"role": "user", "content": prompt}],
            )
            content = await raw.read()
        except APIStatusError as exc:
            # Go 的 SDK 從 400 起才算失敗，SDK 在非 2xx 就丟例外。
            if exc.status_code >= 400:
                raise
            content = await exc.response.aread()
    body = _decode(content.decode("utf-8", "replace"))
    blocks = _field(body, "content", list)
    if not blocks:
        raise ValueError("empty response")
    if _field(blocks[0], "type", str) != "text":
        raise ValueError("unexpected content type")
    # 空字串不是請求失敗，交給解析。
    text = _field(blocks[0], "text", str)
    return _reply(text, body, "usage", "input_tokens", "output_tokens")


async def _gemini(
    prompt: str, model: str, settings: dict[str, Any], api_key: str, base_url: str
) -> Reply:
    client = genai.Client(
        vertexai=False,
        api_key=api_key,
        http_options=types.HttpOptions(
            base_url=base_url,
            api_version="v1beta",  # SDK 預設是 v1，Go 用 v1beta
            timeout=settings["timeout_ms"],
            retry_options=types.HttpRetryOptions(attempts=1),
        ),
    )
    config = types.GenerateContentConfig(
        max_output_tokens=settings["max_output_tokens"],
        temperature=settings["temperature"],
        should_return_http_response=True,
    )
    try:
        async with client.aio as session:
            try:
                response = await session.models.generate_content(
                    model=model, contents=prompt, config=config
                )
                received = response.sdk_http_response.body
            except errors.APIError as exc:
                # Go 接受所有 2xx，SDK 只接受 200。
                if not 200 <= exc.response.status_code < 300:
                    raise
                received = (await exc.response.aread()).decode("utf-8", "replace")
    finally:
        client.close()
    body = _decode(received)
    candidates = _field(body, "candidates", list)
    content = _field(candidates[0] if candidates else None, "content", dict)
    text = "".join(
        _field(part, "text", str)
        for part in _field(content, "parts", list)
        if not _field(part, "thought", bool)
    )
    if not text:
        raise ValueError("empty response text")
    return _reply(
        text,
        body,
        "usageMetadata",
        "promptTokenCount",
        "candidatesTokenCount",
        "thoughtsTokenCount",
    )


# 加一個 provider 只要加一筆。
REGISTRY: dict[str, Adapter] = {
    "openai": Adapter("https://api.openai.com/v1", _openai),
    "anthropic": Adapter("https://api.anthropic.com", _anthropic),
    "gemini": Adapter("https://generativelanguage.googleapis.com", _gemini),
}
