"""run 的選項、檢查與 exit code（REQ-05）。"""

import argparse
import asyncio
import sys
from functools import partial
from pathlib import Path

from graph_port import checkpoints, providers, runner
from graph_port.graph import Deps, build_graph
from graph_port.helper import HelperError
from graph_port.manifest import ManifestError, PromptError, load


class UsageError(Exception):
    """送出請求前就能發現的問題。"""


def _interval(value: str) -> float:
    if float(value) != 0:
        raise argparse.ArgumentTypeError(
            "request intervals are not implemented yet; only 0 is accepted"
        )
    return 0.0


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="python -m graph_port")
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser("run")
    run.add_argument("--dump-dir", type=Path, default=Path("runs/prompts"))
    run.add_argument("--runs-dir", type=Path, default=Path("runs"))
    run.add_argument("--runs", type=int, default=3)
    run.add_argument("--interval", type=_interval, default=0.0)
    run.add_argument("--helper", type=Path, default=Path("bin/gohelper"))
    run.add_argument("--base-url", help="default: the official URL of the provider")
    return parser


async def _run(args: argparse.Namespace, api_key: str) -> int:
    if not api_key:
        raise UsageError("AI_PROVIDER_KEY is not set")
    manifest = load(args.dump_dir)
    adapter = providers.REGISTRY.get(manifest.provider)
    if adapter is None:
        raise UsageError(f"unknown provider {manifest.provider!r}")
    base_url = adapter.default_base_url if args.base_url is None else args.base_url
    try:
        providers.check_base_url(base_url)
    except ValueError as exc:
        raise UsageError(str(exc)) from None
    generate = partial(adapter, settings=manifest.settings, api_key=api_key, base_url=base_url)
    async with checkpoints.open_saver(args.runs_dir / "checkpoints.sqlite") as saver:
        graph = build_graph(saver, Deps(manifest, generate, args.helper.resolve()))
        complete = await runner.run(graph, manifest, args.runs, args.runs_dir / "graph.jsonl")
    return 0 if complete else 1


def main(argv: list[str], api_key: str) -> int:
    args = _parser().parse_args(argv)
    try:
        return asyncio.run(_run(args, api_key))
    except (UsageError, ManifestError, PromptError, HelperError, checkpoints.CheckpointError) as exc:
        print(f"graph_port: {exc}", file=sys.stderr)
        return 1
