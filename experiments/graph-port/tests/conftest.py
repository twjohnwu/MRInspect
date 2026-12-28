"""測試共用的設定：清掉環境變數，提供暫存的 checkpoint 檔、假的 provider 伺服器、
測試題庫與建好的 gohelper。
"""

import json
import os
import socket
import subprocess
import threading
from collections import deque
from collections.abc import Callable, Iterator, Sequence
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[3]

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


@dataclass(frozen=True)
class Reply:
    """送回這個狀態碼與本文；delay 秒之後才送。"""

    body: bytes
    status: int = 200
    delay: float = 0.0


@dataclass(frozen=True)
class Close:
    """收下請求後直接關閉連線。"""


@dataclass(frozen=True)
class Hang:
    """收下請求後不回應，直到 fixture 結束。"""


@dataclass(frozen=True)
class RecordedRequest:
    path: str
    headers: dict[str, str]  # 名稱一律小寫
    body: bytes


def provider_reply(provider: str, text: str = "fake reply") -> bytes:
    """三個 provider 各一份成功的回應本文。"""
    replies = {
        "openai": {
            "id": "resp_fake",
            "object": "response",
            "output": [
                {
                    "type": "message",
                    "id": "msg_fake",
                    "role": "assistant",
                    "status": "completed",
                    "content": [{"type": "output_text", "text": text, "annotations": []}],
                }
            ],
            "usage": {"input_tokens": 11, "output_tokens": 7, "total_tokens": 18},
        },
        "anthropic": {
            "id": "msg_fake",
            "type": "message",
            "role": "assistant",
            "model": "fake-model",
            "content": [{"type": "text", "text": text}],
            "stop_reason": "end_turn",
            "usage": {"input_tokens": 11, "output_tokens": 7},
        },
        "gemini": {
            "candidates": [
                {"content": {"role": "model", "parts": [{"text": text}]}, "finishReason": "STOP"}
            ],
            "usageMetadata": {
                "promptTokenCount": 11,
                "candidatesTokenCount": 5,
                "thoughtsTokenCount": 2,
            },
        },
    }
    return json.dumps(replies[provider], ensure_ascii=False).encode()


def provider_of(path: str) -> str | None:
    """由請求路徑分辨是哪個 provider。"""
    route = path.partition("?")[0]
    if route.endswith("/responses"):
        return "openai"
    if route.endswith("/messages"):
        return "anthropic"
    if route.endswith(":generateContent"):
        return "gemini"
    return None


class FakeProviderServer:
    """綁 127.0.0.1 隨機埠的假 provider。記下每個請求；

    依 enqueue 的順序回應，佇列空了就問 respond，沒有設定就回該 provider 的成功回應。
    任何方法的請求都會記下。
    """

    def __init__(self) -> None:
        self.requests: list[RecordedRequest] = []
        self.max_in_flight = 0  # 同時在處理中（收到、還沒回應）的請求數的最大值
        self._in_flight = 0
        # 依請求內容（例如是哪個 lane 的 prompt）決定回應。
        self.respond: Callable[[RecordedRequest], Reply | Close | Hang] | None = None
        self._script: deque[Reply | Close | Hang] = deque()
        self._lock = threading.Lock()
        self._closing = threading.Event()
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self._server.daemon_threads = True
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )
        self._thread.start()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self._server.server_address[1]}"

    def enqueue(self, *steps: Reply | Close | Hang) -> None:
        with self._lock:
            self._script.extend(steps)

    def close(self) -> None:
        self._closing.set()
        self._server.shutdown()
        self._server.server_close()
        self._thread.join()

    def _handler(self) -> type[BaseHTTPRequestHandler]:
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: object) -> None:
                pass

            def do_POST(self) -> None:
                body = self.rfile.read(int(self.headers.get("content-length", 0)))
                headers = {name.lower(): value for name, value in self.headers.items()}
                request = RecordedRequest(self.path, headers, body)
                with fake._lock:
                    fake.requests.append(request)
                    fake._in_flight += 1
                    fake.max_in_flight = max(fake.max_in_flight, fake._in_flight)
                    step = fake._script.popleft() if fake._script else None
                if step is None and fake.respond is not None:
                    step = fake.respond(request)
                if step is None:
                    provider = provider_of(self.path)
                    step = (
                        Reply(provider_reply(provider)) if provider else Reply(b"{}", status=404)
                    )
                if isinstance(step, Hang):
                    fake._closing.wait()
                if not isinstance(step, Reply):
                    self.close_connection = True
                    return
                fake._closing.wait(step.delay)
                # 在送出回應之前減掉：呼叫端收到回應後立刻送下一個，不算重疊。
                with fake._lock:
                    fake._in_flight -= 1
                try:
                    self.send_response(step.status)
                    self.send_header("content-type", "application/json")
                    self.send_header("content-length", str(len(step.body)))
                    self.end_headers()
                    self.wfile.write(step.body)
                except ConnectionError:
                    pass  # 呼叫端逾時後已經斷線

            do_GET = do_PUT = do_PATCH = do_CONNECT = do_POST

        return Handler


@pytest.fixture
def fake_server(monkeypatch: pytest.MonkeyPatch) -> Iterator[FakeProviderServer]:
    # 開發機的 proxy 設定不能攔下本機的請求。
    monkeypatch.setenv("NO_PROXY", "127.0.0.1,localhost")
    monkeypatch.setenv("no_proxy", "127.0.0.1,localhost")
    server = FakeProviderServer()
    try:
        yield server
    finally:
        server.close()


class CountingProxy:
    """綁 127.0.0.1 隨機埠，只數連線、不回應。當成 proxy，任何對外的請求都會先連到它。"""

    def __init__(self) -> None:
        self._listener = socket.create_server(("127.0.0.1", 0))
        self._accepted = 0
        self._probes = 0  # 其中由 connections() 自己建立的
        self._closing = False
        self._changed = threading.Condition()
        self._thread = threading.Thread(target=self._accept, daemon=True)
        self._thread.start()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self._listener.getsockname()[1]}"

    def _accept(self) -> None:
        while True:
            try:
                connection, _ = self._listener.accept()
            except OSError:
                return
            if self._closing:
                connection.close()
                return
            # 先數再關：對方看到關閉時，這個連線已經數過了。
            with self._changed:
                self._accepted += 1
                self._changed.notify_all()
            connection.close()

    def connections(self) -> int:
        """呼叫之前的連線數，不含本方法自己建立的。

        自己連一次並等對方關閉：連線依序被接受，之前的那時都數過了。
        """
        with socket.create_connection(self._listener.getsockname(), timeout=10) as probe:
            probe.recv(1)
        self._probes += 1
        with self._changed:
            counted = self._changed.wait_for(lambda: self._accepted >= self._probes, timeout=10)
            assert counted, "計數伺服器沒有接受自己的連線"
            return self._accepted - self._probes

    def close(self) -> None:
        # 關閉監聽不一定喚醒 accept，所以自己連一次。
        self._closing = True
        socket.create_connection(self._listener.getsockname(), timeout=10).close()
        self._thread.join()
        self._listener.close()


@pytest.fixture
def counting_proxy() -> Iterator[CountingProxy]:
    proxy = CountingProxy()
    try:
        yield proxy
    finally:
        proxy.close()


CASE_LANES = ("alpha", "beta", "gamma")
CASE_ID = "case-fixture"


def lane_declaration(lane: str) -> str:
    declaration = (
        f"  - id: {lane}\n    enabled: true\n    template: projects/templates/{lane}.md\n"
        f"    intent: check {lane}\n    resources:\n      sets: []\n"
    )
    # 一個 lane 指定自己的模型，才分得出請求用的是哪一個。
    return declaration + ("    model: gpt-5\n" if lane == "gamma" else "")


def write_case_set(root: Path, case_ids: Sequence[str], lanes: Sequence[str]) -> Path:
    """gohelper dump 的工作目錄：指定的題與啟用的 lane。

    題庫與 diff 在 dump 的預設位置 eval/quality-cases.yaml 與 eval/quality-cases/。
    """
    changed = "testdata/quality-fixture/alpha.go"
    files = {
        "eval/quality-cases.yaml": "".join(
            f"- id: {case_id}\n  kind: planted\n  diff: {case_id}.diff\n"
            f"  title: change of {case_id}\n  description: a fixture change\n"
            f"  regions:\n    - file: {changed}\n      start_line: 11\n      end_line: 11\n"
            for case_id in case_ids
        ),
        **{
            f"eval/quality-cases/{case_id}.diff": (
                f"diff --git a/{changed} b/{changed}\n--- a/{changed}\n+++ b/{changed}\n"
                "@@ -10,3 +10,4 @@\n first := 1\n+added := 1\n second := 2\n third := 3\n"
            )
            for case_id in case_ids
        },
        "projects/registry.yaml": "defaultSystem: demo\nservices: {}\n",
        "projects/resources.yaml": "sets: []\n",
        "projects/lanes.yaml": "lanes:\n" + "".join(map(lane_declaration, lanes)),
        "projects/demo/system.yaml": "name: Demo\ndescription: a demo system\n",
        "projects/_shared/general.md": "Shared rule.\n",
        **{f"projects/templates/{lane}.md": f"{lane} lane.\n" for lane in lanes},
    }
    for name, body in files.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body, encoding="utf-8")
    return root


@pytest.fixture
def case_set(tmp_path: Path) -> Path:
    """gohelper dump 的工作目錄：一題、三個啟用的 lane。"""
    return write_case_set(tmp_path / "case-set", (CASE_ID,), CASE_LANES)


@pytest.fixture(scope="session")
def gohelper(tmp_path_factory: pytest.TempPathFactory) -> Path:
    """每個測試階段建置一次，不使用也不覆蓋 bin/gohelper。"""
    binary = tmp_path_factory.mktemp("gohelper") / "gohelper"
    subprocess.run(
        ["go", "build", "-o", str(binary), "./experiments/graph-port/gohelper"],
        cwd=REPO_ROOT,
        check=True,
    )
    return binary
