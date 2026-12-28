"""run 與 resume 的選項、檢查與 exit code（REQ-05、REQ-07）。"""

import argparse
import asyncio
import math
import sys
from functools import partial
from pathlib import Path

from graph_port import checkpoints, extended, providers, results, runner, usage
from graph_port.clock import ClockError, FileClock, MonotonicClock, Pacer
from graph_port.graph import Deps, build_graph
from graph_port.helper import HelperError
from graph_port.manifest import Manifest, ManifestError, PromptError, load

# 兩個請求的預設間隔秒數（internal/toolselecteval/options.go）。
DEFAULT_INTERVAL = 13.0
# 在 --runs-dir 裡。
CHECKPOINT_FILE = "checkpoints.sqlite"
# --runs 與 --attempts 可以給的值（internal/qualityeval 的上限是 3）。
ONE_TO_THREE = (1, 2, 3)


class UsageError(Exception):
    """送出請求前就能發現的問題。"""


def _seconds(value: str) -> float:
    seconds = float(value)
    if not math.isfinite(seconds) or seconds < 0:
        raise argparse.ArgumentTypeError("must be a number of seconds, 0 or more")
    return seconds


def _positive_seconds(value: str) -> float:
    seconds = _seconds(value)
    if seconds == 0:
        raise argparse.ArgumentTypeError("must be more than 0 seconds")
    return seconds


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="python -m graph_port")
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser("run")
    run.add_argument("--dump-dir", type=Path, default=Path("runs/prompts"))
    run.add_argument("--runs-dir", type=Path, default=Path("runs"))
    run.add_argument("--case", action="append", help="repeatable; default: every case")
    run.add_argument("--runs", type=int, choices=ONE_TO_THREE, default=3)
    run.add_argument("--attempts", type=int, choices=ONE_TO_THREE, default=1)
    run.add_argument("--interval", type=_seconds, default=DEFAULT_INTERVAL)
    run.add_argument("--graph", choices=("port", "extended"), default="port")
    run.add_argument("--helper", type=Path, default=Path("bin/gohelper"))
    run.add_argument("--base-url", help="default: the official URL of the provider")
    run.add_argument("--test-clock", type=Path, help="for tests: a file holding the seconds")
    run.add_argument("--review-timeout", type=_positive_seconds, help="for tests: seconds")
    run.add_argument(
        "--test-graph-version", type=int, default=checkpoints.GRAPH_VERSION, help="for tests"
    )
    resume = commands.add_parser("resume")
    resume.add_argument("thread_id")
    resume.add_argument("--runs-dir", type=Path, default=Path("runs"))
    resume.add_argument(
        "--confirm", required=True, help='comma-separated ids of the true findings, or ""'
    )
    return parser


def _case_ids(manifest: Manifest, chosen: list[str] | None) -> list[str]:
    """要跑的題，依 manifest 的順序。"""
    if chosen is None:
        return list(manifest.cases)
    unknown = [case_id for case_id in chosen if case_id not in manifest.cases]
    if unknown:
        raise UsageError(f"the manifest has no case {unknown[0]!r}")
    return [case_id for case_id in manifest.cases if case_id in chosen]


async def _run(args: argparse.Namespace, api_key: str) -> int:
    if not api_key:
        raise UsageError("AI_PROVIDER_KEY is not set")
    manifest = load(args.dump_dir)
    case_ids = _case_ids(manifest, args.case)
    adapter = providers.REGISTRY.get(manifest.provider)
    if adapter is None:
        raise UsageError(f"unknown provider {manifest.provider!r}")
    base_url = adapter.default_base_url if args.base_url is None else args.base_url
    try:
        providers.check_base_url(base_url)
    except ValueError as exc:
        raise UsageError(str(exc)) from None
    clock = MonotonicClock()
    if args.test_clock is not None:
        clock = FileClock(args.test_clock)
        clock.now()  # 讀不到就在送出請求前結束
    review_timeout = args.review_timeout
    if review_timeout is None:
        review_timeout = runner.BASE_REVIEW_TIMEOUT + args.interval * len(manifest.enabled_lanes)
    if args.graph == "extended":
        build, flow = extended.build_graph, extended.flow(args.runs_dir)
    else:
        build, flow = build_graph, runner.port_flow(args.runs_dir, args.attempts)
    options = runner.Options(
        case_ids=case_ids,
        runs=args.runs,
        attempts=args.attempts,
        review_timeout=review_timeout,
        graph_version=args.test_graph_version,
        flow=flow,
    )
    recorder = usage.Recorder(usage.usage_file(args.runs_dir), manifest.digest, flow.graph)
    deps = Deps(
        manifest,
        generate=partial(
            adapter, settings=manifest.settings, api_key=api_key, base_url=base_url
        ),
        helper=args.helper.resolve(),
        pacer=Pacer(args.interval, clock),
        clock=clock,
        usage=recorder,
        attempts=args.attempts,
    )
    async with checkpoints.open_saver(args.runs_dir / CHECKPOINT_FILE) as saver:
        return await runner.run(
            build(saver, deps),
            manifest,
            options,
            requests_sent=lambda: deps.requests,
            totals=partial(usage.totals, recorder.file, manifest.digest),
        )


async def _resume(args: argparse.Namespace) -> int:
    """不需要 key，不讀 manifest，不呼叫 gohelper，不送請求。"""
    file = args.runs_dir / CHECKPOINT_FILE
    if not file.is_file():
        raise UsageError(f"there is no checkpoint file {file}")
    async with checkpoints.open_saver(file) as saver:
        summary = await extended.resume(
            extended.build_graph(saver, None),
            args.thread_id,
            args.confirm,
            results.extended_file(args.runs_dir),
        )
    runner.print_line(summary)
    return 0


def main(argv: list[str], api_key: str) -> int:
    args = _parser().parse_args(argv)
    try:
        command = _resume(args) if args.command == "resume" else _run(args, api_key)
        return asyncio.run(command)
    except (
        UsageError,
        ManifestError,
        PromptError,
        HelperError,
        ClockError,
        results.ResultError,
        usage.UsageWriteError,
        checkpoints.CheckpointError,
        extended.ResumeError,
    ) as exc:
        print(f"graph_port: {exc}", file=sys.stderr)
        return 1
