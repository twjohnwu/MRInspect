"""gohelper dump 寫出的 prompt 目錄（REQ-03）。"""

import hashlib
import json
from dataclasses import dataclass
from pathlib import Path
from typing import Any

FORMAT = 1


class ManifestError(Exception):
    """manifest.json 讀不到或格式不對。"""


class PromptError(Exception):
    """prompt 檔讀不到或內容與 manifest 不符。訊息是固定文字，會進 checkpoint。"""


@dataclass(frozen=True)
class Manifest:
    directory: Path
    digest: str  # manifest.json 的 sha256
    provider: str
    model: str
    lane_order: list[str]
    enabled_lanes: list[str]
    settings: dict[str, Any]
    cases: dict[str, dict[str, Any]]  # 題的 id 對應到那一題，順序同 manifest

    def prompt_entry(self, case_id: str, lane: str) -> dict[str, str]:
        [entry] = [p for p in self.cases[case_id]["prompts"] if p["lane"] == lane]
        return entry

    def read_prompt(self, entry: dict[str, str]) -> str:
        root = self.directory.resolve()
        path = (root / entry["file"]).resolve()
        if not path.is_relative_to(root):
            raise PromptError("a prompt file is outside the prompt directory")
        try:
            data = path.read_bytes()
        except OSError:
            raise PromptError("a prompt file cannot be read") from None
        if hashlib.sha256(data).hexdigest() != entry["sha256"]:
            raise PromptError("a prompt file does not match its sha256")
        return data.decode("utf-8")


def load(directory: Path) -> Manifest:
    file = directory / "manifest.json"
    try:
        content = file.read_bytes()
        data = json.loads(content)
        if data["format"] != FORMAT:
            raise ManifestError(f"{file}: format is not {FORMAT}")
        return Manifest(
            directory=directory,
            digest=hashlib.sha256(content).hexdigest(),
            provider=data["provider"],
            model=data["model"],
            lane_order=data["lane_order"],
            enabled_lanes=data["enabled_lanes"],
            settings=data["settings"],
            cases={case["id"]: case for case in data["cases"]},
        )
    except (OSError, ValueError, KeyError, TypeError) as exc:
        raise ManifestError(f"{file}: cannot read the manifest ({type(exc).__name__})") from None
