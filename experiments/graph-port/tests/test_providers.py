"""三個 provider 的轉接函式（REQ-04）。

test_sdk_probe_ 開頭的測試只用套件與小圖，確認設計依賴的行為；它們失敗時停下來回報，
不要改預期值。
"""

import asyncio
import importlib
import json
import sqlite3
import time
from contextlib import closing
from pathlib import Path
from typing import Any

import pytest
from google import genai
from google.genai import types
from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

from conftest import FakeProviderServer, Reply, provider_reply
from probe_graph import INITIAL_STATE, build_graph, lane_result, thread

FAKE_KEY = "fake-provider-credential"
MODEL = "fake-model"

REPLIES_DIR = Path(__file__).with_name("fixtures") / "provider-replies"

# S-04 要求每個 provider 都要有的案例。Go 的測試有同一份清單。
COMMON_CASES = ("single-text", "no-content", "lone-surrogate")
REPLY_CASES = {
    "openai": (*COMMON_CASES, "reasoning-and-two-messages", "non-output-text-content"),
    "anthropic": (*COMMON_CASES, "thinking-before-text", "second-text-block", "empty-text-block"),
    "gemini": (*COMMON_CASES, "thought-between-texts", "two-candidates"),
}

REPLY_SETTINGS = {
    "openai": {"max_output_tokens": 1234, "temperature": None, "timeout_ms": 5000, "store": False},
    "anthropic": {"max_output_tokens": 1234, "temperature": None, "timeout_ms": 5000, "store": None},
    "gemini": {"max_output_tokens": 1234, "temperature": 0.1, "timeout_ms": 5000, "store": None},
}


def checkpoint_content(checkpoint_file: Path) -> bytes:
    """checkpoint 檔裡每一列、每一欄的內容。"""
    with closing(sqlite3.connect(f"file:{checkpoint_file}?mode=ro", uri=True)) as conn:
        return b"\n".join(
            value if isinstance(value, bytes) else str(value).encode()
            for table in ("checkpoints", "writes")
            for row in conn.execute(f"SELECT * FROM {table}")
            for value in row
        )


async def test_sdk_probe_configurable_with_only_thread_id_stores_no_other_setting(
    tmp_path: Path,
) -> None:
    key = "probe-key-held-by-closure"
    marker = "probe-marker-put-in-configurable"
    seen: list[str] = []

    async def lane(payload: dict[str, Any]) -> dict[str, Any]:
        seen.append(key)
        return lane_result(payload["lane"])

    async def checkpoint_after_run(name: str, config: dict[str, Any]) -> bytes:
        checkpoint_file = tmp_path / f"{name}.sqlite"
        async with AsyncSqliteSaver.from_conn_string(str(checkpoint_file)) as saver:
            await build_graph(saver, lane).ainvoke(INITIAL_STATE, config, durability="async")
        return checkpoint_content(checkpoint_file)

    only_thread_id = await checkpoint_after_run("closure", thread("probe-closure"))
    control = thread("probe-control")
    control["configurable"]["probe_marker"] = marker
    with_marker = await checkpoint_after_run("control", control)

    assert seen, "節點沒有執行過，這個檢查沒有意義"
    assert key.encode() not in only_thread_id, "閉包裡的 key 出現在 checkpoint"
    assert marker.encode() in with_marker, "對照組找不到標記字串，這個檢查分辨不出結果"


def gemini_client(
    base_url: str, timeout_ms: int | None = None, api_version: str | None = None
) -> genai.Client:
    return genai.Client(
        vertexai=False,
        api_key=FAKE_KEY,
        http_options=types.HttpOptions(
            base_url=base_url,
            api_version=api_version,
            timeout=timeout_ms,
            retry_options=types.HttpRetryOptions(attempts=1),
        ),
    )


async def test_sdk_probe_should_return_http_response_keeps_body_and_is_not_sent(
    fake_server: FakeProviderServer,
) -> None:
    served = provider_reply("gemini", "回應本文 body")
    fake_server.enqueue(Reply(served))

    response = await gemini_client(fake_server.url).aio.models.generate_content(
        model=MODEL,
        contents="prompt",
        config=types.GenerateContentConfig(
            max_output_tokens=1234, temperature=0.1, should_return_http_response=True
        ),
    )

    [request] = fake_server.requests
    sent = json.loads(request.body)
    assert set(sent) == {"contents", "generationConfig"}
    assert set(sent["generationConfig"]) == {"maxOutputTokens", "temperature"}
    assert response.sdk_http_response.body.encode() == served


async def test_sdk_probe_google_genai_timeout_is_milliseconds_and_path_is_versioned(
    fake_server: FakeProviderServer,
) -> None:
    # 單位若是秒，伺服器會在時限內回應，呼叫不會丟例外，測試失敗而不是卡住。
    timeout_ms, reply_after = 1000, 5.0
    fake_server.enqueue(Reply(provider_reply("gemini"), delay=reply_after))
    client = gemini_client(f"{fake_server.url}/prefix", timeout_ms)

    started = time.monotonic()
    with pytest.raises(Exception) as raised:
        async with asyncio.timeout(reply_after * 4):  # 只防止卡住
            await client.aio.models.generate_content(model=MODEL, contents="prompt")
    elapsed = time.monotonic() - started

    assert "Timeout" in type(raised.value).__name__, repr(raised.value)
    assert timeout_ms / 1000 * 0.8 <= elapsed < reply_after - 2, f"{elapsed:.2f} 秒"

    # 沒有指定版本時 SDK 用 v1（Go 的 SDK 用 v1beta）；指定 api_version 可以改。
    pinned = gemini_client(f"{fake_server.url}/prefix", api_version="v1beta")
    await pinned.aio.models.generate_content(model=MODEL, contents="prompt")
    assert [request.path for request in fake_server.requests] == [
        f"/prefix/v1/models/{MODEL}:generateContent",
        f"/prefix/v1beta/models/{MODEL}:generateContent",
    ]


def load_providers() -> Any:
    """在測試裡才載入：轉接函式還不存在時，是這個測試失敗，不是整個檔收集失敗。"""
    try:
        return importlib.import_module("graph_port.providers")
    except ModuleNotFoundError as exc:
        pytest.fail(f"找不到轉接函式 graph_port.providers（{exc}）", pytrace=False)


def as_go_decodes(text: str) -> str:
    """不成對的 surrogate 換成 U+FFFD，與 gohelper 解開 ASCII 跳脫的結果相同。"""
    return text.encode("utf-16-le", "surrogatepass").decode("utf-16-le", "replace")


async def test_reply_text_matches_go(fake_server: FakeProviderServer) -> None:
    providers = load_providers()
    mismatches = []
    for provider, required in REPLY_CASES.items():
        directory = REPLIES_DIR / provider
        cases = sorted(
            path.name.removesuffix(".response.json")
            for path in directory.glob("*.response.json")
        )
        missing = sorted(set(required) - set(cases))
        assert not missing, f"{provider} 缺少案例檔：{missing}"
        assert len(list(directory.glob("*.expected.json"))) == len(cases), provider

        base_url = fake_server.url + ("/v1" if provider == "openai" else "")
        for case in cases:
            body = (directory / f"{case}.response.json").read_bytes()
            expected = json.loads((directory / f"{case}.expected.json").read_bytes())
            fake_server.enqueue(Reply(body))
            sent_before = len(fake_server.requests)
            try:
                reply = await providers.REGISTRY[provider](
                    "prompt",
                    MODEL,
                    REPLY_SETTINGS[provider],
                    api_key=FAKE_KEY,
                    base_url=base_url,
                )
                got = {"text": as_go_decodes(reply.text)}
            except providers.ProviderError:
                got = {"failed": True}
            assert len(fake_server.requests) == sent_before + 1, f"{provider}/{case}"
            if got != expected:
                mismatches.append(f"{provider}/{case}: {got!r}，預期 {expected!r}")
    assert not mismatches, "\n".join(mismatches)


# S-06 與 REQ-04：以子行程執行 python -m graph_port run，對本機的假伺服器。

import os  # noqa: E402
import shutil  # noqa: E402
import struct  # noqa: E402
import subprocess  # noqa: E402
import sys  # noqa: E402

from conftest import CASE_ID, CASE_LANES, Close, Hang, RecordedRequest  # noqa: E402

PROJECT_DIR = Path(__file__).resolve().parents[1]

MAX_TOKENS_ENV = {
    "openai": "OPENAI_MAX_TOKENS",
    "anthropic": "ANTHROPIC_MAX_TOKENS",
    "gemini": "GEMINI_MAX_TOKENS",
}
# REQ-04 的表：dump 以單次時限 90000 毫秒產生的 manifest。
WIRE_SETTINGS = {
    "openai": {"max_output_tokens": 1234, "temperature": None, "timeout_ms": 60000, "store": False},
    "anthropic": {
        "max_output_tokens": 1234,
        "temperature": None,
        "timeout_ms": 90000,
        "store": None,
    },
    "gemini": {"max_output_tokens": 1234, "temperature": 0.1, "timeout_ms": 90000, "store": None},
}
# 500 的回應本文有兩行，第一行是 key 接 500 個字。
ERROR_BODY = (FAKE_KEY + "錯" * 500 + "\nsecond-line-of-the-body\n").encode()


def sent_prompt(provider: str, request: RecordedRequest) -> str:
    """請求裡唯一的使用者訊息；順便確認沒有系統訊息、工具或結構化輸出。"""
    body = json.loads(request.body)
    if provider == "openai":
        assert set(body) <= {"model", "input", "max_output_tokens", "store"}, sorted(body)
        return body["input"]
    if provider == "anthropic":
        assert set(body) <= {"model", "max_tokens", "messages"}, sorted(body)
        [message] = body["messages"]
        assert message["role"] == "user"
        content = message["content"]
    else:
        assert set(body) <= {"contents", "generationConfig"}, sorted(body)
        [message] = body["contents"]
        assert message["role"] == "user"
        content = message["parts"]
    if isinstance(content, str):
        return content
    [part] = content
    return part["text"]


def check_wire(provider: str, request: RecordedRequest, model: str, settings: dict) -> None:
    """模型、輸出 token 上限、temperature 與 store 等於 settings；null 表示沒有這個欄位。"""
    body = json.loads(request.body)
    fields, limit = body, "max_output_tokens"
    if provider == "gemini":
        fields, limit = body["generationConfig"], "maxOutputTokens"
        assert request.path == f"/v1beta/models/{model}:generateContent"
    else:
        assert body["model"] == model
        if provider == "anthropic":
            limit = "max_tokens"
    assert fields[limit] == settings["max_output_tokens"]
    if settings["temperature"] is None:
        assert "temperature" not in fields
    else:
        as_float32 = lambda value: struct.pack("f", value)  # noqa: E731
        assert as_float32(fields["temperature"]) == as_float32(settings["temperature"])
    if settings["store"] is None:
        assert "store" not in fields
    else:
        assert fields["store"] is settings["store"]


def dump_prompts(gohelper: Path, case_set: Path, provider: str, out: Path) -> None:
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(case_set.parent),
        "AI_PROVIDER": provider,
        MAX_TOKENS_ENV[provider]: "1234",
        "AI_PER_CALL_TIMEOUT_MS": "90000",
    }
    subprocess.run([str(gohelper), "dump", str(out)], cwd=case_set, env=env, check=True)


def redirect_environment(home: Path, trap_url: str) -> dict[str, str]:
    """子行程的環境：SDK 的 base URL、額外標頭與追蹤都指到第二個假伺服器。

    proxy 也指到它，所以任何連到本機以外的請求都停在那裡。
    """
    header = "x-redirect-probe: from-environment"
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "TMPDIR": str(home),
        "AI_PROVIDER_KEY": FAKE_KEY,
        "HTTP_PROXY": trap_url,
        "HTTPS_PROXY": trap_url,
        "NO_PROXY": "127.0.0.1,localhost",
        "OPENAI_BASE_URL": f"{trap_url}/v1",
        "OPENAI_CUSTOM_HEADERS": header,
        "ANTHROPIC_BASE_URL": trap_url,
        "ANTHROPIC_CUSTOM_HEADERS": header,
        "GOOGLE_GEMINI_BASE_URL": trap_url,
        "LANGSMITH_TRACING": "true",
        "LANGSMITH_ENDPOINT": trap_url,
        "LANGSMITH_API_KEY": "fake-tracing-credential",
        "LANGCHAIN_TRACING_V2": "true",
        "LANGCHAIN_ENDPOINT": trap_url,
        "LANGCHAIN_API_KEY": "fake-tracing-credential",
    }
    return env


def run_graph_port(
    env: dict[str, str], gohelper: Path, dump_dir: Path, runs_dir: Path, base_url: str
) -> subprocess.CompletedProcess[bytes]:
    command = [sys.executable, "-m", "graph_port", "run"]
    command += ["--dump-dir", str(dump_dir), "--runs-dir", str(runs_dir)]
    command += ["--runs", "1", "--interval", "0"]
    command += ["--helper", str(gohelper), "--base-url", base_url]
    result = subprocess.run(command, cwd=PROJECT_DIR, env=env, capture_output=True, timeout=60)
    if b"No module named graph_port" in result.stderr:
        pytest.fail(
            "python -m graph_port run 還不存在：" + result.stderr.decode(errors="replace").strip(),
            pytrace=False,
        )
    assert FAKE_KEY.encode() not in result.stdout, "key 出現在 stdout"
    assert FAKE_KEY.encode() not in result.stderr, "key 出現在 stderr"
    for path in runs_dir.rglob("*"):
        if path.is_file():
            assert FAKE_KEY.encode() not in path.read_bytes(), f"key 出現在 {path.name}"
    return result


def review_line(result: subprocess.CompletedProcess[bytes]) -> dict[str, Any]:
    """一題一次：stdout 恰好一行有 case 欄位。"""
    result.stdout.decode("ascii")  # 只用 ASCII 跳脫
    lines = [json.loads(line) for line in result.stdout.splitlines()]
    [line] = [line for line in lines if "case" in line]
    assert set(line) >= {"case", "run", "complete", "origin", "failed_lanes", "findings"}
    assert (line["case"], line["run"], line["origin"]) == (CASE_ID, 1, "sent")
    return line


def check_all_lanes_failed(result: subprocess.CompletedProcess[bytes]) -> None:
    line = review_line(result)
    assert result.returncode != 0
    assert line["complete"] is False
    assert line["findings"] == []
    # 每一項指出 lane 與種類。
    failed = [set(entry.values()) for entry in line["failed_lanes"]]
    assert sorted(failed, key=sorted) == sorted(
        ({lane, "generate"} for lane in CASE_LANES), key=sorted
    )


def test_request_settings_errors_and_key(
    fake_server: FakeProviderServer, case_set: Path, gohelper: Path, tmp_path: Path
) -> None:
    trap = FakeProviderServer()
    try:
        env = redirect_environment(tmp_path, trap.url)
        for provider in MAX_TOKENS_ENV:
            check_provider(provider, fake_server, env, case_set, gohelper, tmp_path)
        check_refusals(fake_server, env, gohelper, tmp_path)
        assert [request.path for request in trap.requests] == []
    finally:
        trap.close()


def check_provider(
    provider: str,
    fake_server: FakeProviderServer,
    env: dict[str, str],
    case_set: Path,
    gohelper: Path,
    tmp_path: Path,
) -> None:
    dump_dir = tmp_path / provider / "prompts"
    dump_prompts(gohelper, case_set, provider, dump_dir)
    manifest = json.loads((dump_dir / "manifest.json").read_bytes())
    prompts = manifest["cases"][0]["prompts"]
    lane_of = {(dump_dir / p["file"]).read_bytes().decode(): p["lane"] for p in prompts}
    models = {p["lane"]: p["model"] for p in prompts}
    base_url = fake_server.url + ("/v1" if provider == "openai" else "")

    def run(name: str) -> tuple[subprocess.CompletedProcess[bytes], list[str]]:
        """跑一次，回傳結果與依序收到請求的 lane。"""
        before = len(fake_server.requests)
        runs_dir = tmp_path / provider / name
        result = run_graph_port(env, gohelper, dump_dir, runs_dir, base_url)
        requests = fake_server.requests[before:]
        return result, [lane_of[sent_prompt(provider, request)] for request in requests]

    def reply_of_lane(request: RecordedRequest) -> Reply:
        lane = lane_of[sent_prompt(provider, request)]
        text = "```json\n" + json.dumps({"laneId": lane, "findings": []}) + "\n```"
        return Reply(provider_reply(provider, text))

    fake_server.respond = reply_of_lane
    before = len(fake_server.requests)
    result, lanes = run("success")
    assert "settings" in manifest, "manifest.json 沒有 settings"
    assert manifest["settings"] == pytest.approx(WIRE_SETTINGS[provider])
    assert lanes == list(CASE_LANES), result.stderr.decode(errors="replace")
    for lane, request in zip(lanes, fake_server.requests[before:]):
        check_wire(provider, request, models[lane], manifest["settings"])
        assert any(FAKE_KEY in value for value in request.headers.values()), "請求沒有帶 key"
        assert "x-redirect-probe" not in request.headers
    line = review_line(result)
    assert result.returncode == 0, result.stderr.decode(errors="replace")
    assert (line["complete"], line["failed_lanes"], line["findings"]) == (True, [], [])
    assert (tmp_path / provider / "success" / "checkpoints.sqlite").is_file()

    fake_server.enqueue(*[Reply(ERROR_BODY, status=500)] * len(CASE_LANES))
    result, lanes = run("http-500")
    assert lanes == list(CASE_LANES)
    check_all_lanes_failed(result)
    stderr_lines = result.stderr.splitlines()
    assert all(len(line) <= 200 for line in stderr_lines), stderr_lines
    assert b"second-line-of-the-body" not in result.stderr
    # 每次失敗的呼叫印一行。
    assert len([line for line in stderr_lines if b"500" in line]) == len(CASE_LANES), stderr_lines

    fake_server.enqueue(*[Close()] * len(CASE_LANES))
    result, lanes = run("closed")
    assert lanes == list(CASE_LANES)
    check_all_lanes_failed(result)

    manifest["settings"]["timeout_ms"] = 1000
    (dump_dir / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
    fake_server.enqueue(*[Hang()] * len(CASE_LANES))
    result, lanes = run("no-reply")
    assert lanes == list(CASE_LANES)
    check_all_lanes_failed(result)


def check_refusals(
    fake_server: FakeProviderServer, env: dict[str, str], gohelper: Path, tmp_path: Path
) -> None:
    """沒有 key、不認得的 provider、不是本機的 http base URL：非 0，沒有請求。"""
    dump_dir = tmp_path / "openai" / "prompts"
    unknown_dir = tmp_path / "unknown" / "prompts"
    shutil.copytree(dump_dir, unknown_dir)
    manifest = json.loads((unknown_dir / "manifest.json").read_bytes())
    manifest["provider"] = "no-such-provider"
    (unknown_dir / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")

    fake_server.respond = None
    local = f"{fake_server.url}/v1"
    keyless = {name: value for name, value in env.items() if name != "AI_PROVIDER_KEY"}
    sent_before = len(fake_server.requests)
    for name, run_env, prompts, base_url in (
        ("no-key", keyless, dump_dir, local),
        ("unknown-provider", env, unknown_dir, local),
        # 萬一真的送出，請求停在 proxy 指到的第二個假伺服器。
        ("remote-http", env, dump_dir, "http://example.com"),
    ):
        result = run_graph_port(run_env, gohelper, prompts, tmp_path / name, base_url)
        assert result.returncode != 0, name
        if name == "unknown-provider":
            assert b"no-such-provider" in result.stderr
    assert len(fake_server.requests) == sent_before
