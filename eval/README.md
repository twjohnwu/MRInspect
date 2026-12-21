# Evaluation

## What eval measures

The review evaluation runs each fixture diff through each review mode
(single, multi, reflect) and records the raw review output and token
breakdown. It is qualitative: a human reads the output. There is no scoring,
no precision/recall, and no pass/fail judgement of review quality.
`ok`/`failed` in the report mean only that the mode-run completed or errored
— not that the review itself was good.

Each successful mode-run section in the report carries a line `Findings: available=<bool> partial=<bool> count=<n>` after the review text; failed mode-runs have no such line.

## Modes × fixtures

| fixture | single | multi | reflect |
|---|---|---|---|
| 01-echo-cut-earliest-marker.diff | ok | ok | ok |
| 02-logger-metrics-race.diff | ok | ok | ok |
| 03-lane-overlays-config.diff | ok | ok | ok |
| 04-lane-topk-default.diff | ok | ok | ok |

See `eval/REPORT.md` for the full raw output per fixture/mode, and
`eval/fixtures/README.md` for what each fixture contains.

## Offline retrieval check

`mrinspect eval -retrieval` replays each fixture through the production lane
query path against a local store. Fixtures live at
`eval/retrieval-fixtures/<system>/` — the subdirectory name is the system;
`-fixtures` only overrides this when passed explicitly (the review eval above
still defaults to `eval/fixtures`). For every fixture/lane/set it reports three
arms — `off` (BM25 top-k), `shuffle` (the same 4×k BM25 candidate pool
reordered with fixed seeds, averaged over 20 runs; a control arm with no
embedding calls) and `on` (embedding rerank) — over three golden tiers from
`eval/retrieval-golden.yaml`: `relevant` and `paraphrase` sections score
recall@k and MRR, `distractors` sections are counted when they appear in the
top k. The numbers are written to `eval/RETRIEVAL.md`: a header line
`retrieve_ms: off_mean=<int> on_mean=<int> (n=<int>)`, a main table with a
leading `system` column, and two aggregate tables — `## Mean by k` (k=1, 3,
TopK; recall only) and `## Distractors by category` (scope/version/
responsibility/lexical/neighbor). The report lists numbers only — it does not
summarise or draw any conclusion about retrieval quality; readers draw their
own.

## Tool-selection check

`mrinspect eval -tools` measures whether a model picks the right MCP tool, and
the right key arguments, for a request. Each question in `eval/tool-prompts.yaml`
(24 questions: six each for `review_mr`, `list_findings`, `review_history`, and
six labelled `none` that no tool should serve) is sent to the configured model
together with the tool definitions of `mrinspect mcp`. The model's first tool
call is recorded and scored against the label. No tool is executed and nothing
is posted. It does not measure review quality.

```bash
make build
./bin/mrinspect eval -tools
./bin/mrinspect eval -tools -degrade review_history
```

| Flag | Meaning | Default |
|---|---|---|
| `-tools` | Run the tool-selection check instead of the review evaluation. Cannot be combined with `-retrieval`. | off |
| `-degrade <tool>` | Also run a second variant in which the description of this tool is replaced by `A tool.`; `<tool>` must be one of the server's three tools. Needs `-tools`. | none |
| `-interval <duration>` | Minimum time between two requests, e.g. `13s` or `1m`. Needs `-tools`. | `13s` |

`-report PATH` sets the report path (default `eval/TOOLS.md`). `-fixtures`,
`-store` and `-modes` are ignored with `-tools`. Fixed values: each question is
asked 3 times, and the model's answers are kept in
`.mrinspect-eval/tool-selection.jsonl`.

Configuration is the same provider, model and key settings as the other eval
commands (`AI_PROVIDER`, `AI_PROVIDER_KEY`, and the provider's model variable;
see `docs/us/configuration.md`). A local `.env` is read. No GitLab setting is
needed: the command never calls GitLab.

### Cost and pacing

A run without `-degrade` is 24 questions x 3 runs = 72 requests; with
`-degrade` it is 90 (the degraded round sends only the 6 questions labelled
with that tool, 6 x 3 = 18 requests). The run waits at least `-interval`
between two sent requests. Nothing is retried. After 3 consecutive failed
requests (an error or an empty reply) the run stops sending; runs that already
have a stored result are still used, and the rest count as unfinished.
Requests go out round by round (run 1 of every question, then run 2, then
run 3), so one question that always fails no longer stops the run; three
neighbouring always-failing questions still would.

Every completed run is appended to the state file, and a later run sends only
what is missing. On a small daily quota, repeat the same command on later days
until it exits 0. A stored result is reused only while the prompt text, the
tool definitions (name, description, input schema), the provider and the model
are unchanged; changing any of them makes those runs count as missing. Renaming
a question id or changing its labels does not: answers are re-scored from the
state file each time.

### Outputs

A finished run writes the report `eval/TOOLS.md` and exits 0. An unfinished run
writes `eval/TOOLS.incomplete.md` instead (its status line starts with
`INCOMPLETE`), leaves any earlier `eval/TOOLS.md` untouched and exits non-zero.
The results it did get stay in the state file. With `-report`, the unfinished
file is the report path with its extension replaced by `.incomplete.md`.

The check is not part of CI. With `CI=true` the command refuses to start unless
`MRI_EVAL_ALLOW_CI=true` is set.

### Reading the report

The report file is written in Traditional Chinese. Its sections are `整體命中率`
(overall hit rates: `嚴格命中率` strict, `工具命中率` tool-only), `依標註工具分組`
(by labelled tool), `逐題結果` (per question) and, for a `-degrade` run,
`鑑別力檢查` (signal check). The `signal:` line and the `INCOMPLETE` prefix are in
English.

- **Strict hit rate**: the model's first call is the labelled tool and every
  labelled argument equals the model's value (extra arguments are ignored). For
  a `none` question, a hit means no tool call at all.
- **Tool-only hit rate**: only the tool name has to match.
- **By labelled tool**: the same two rates grouped by the question's label.
- **Per question**: one result per run. `none` means the model called no tool;
  `other` means it called a tool that is not one of the server's; `-` means the
  run is unfinished. The last column says whether the runs disagreed.
- **`signal` line** (only with `-degrade`): compares strict hits on the
  questions labelled with the degraded tool (18 runs) between the two variants.
  In order: `signal: unknown` if any of those runs is unfinished;
  `signal: none` if the normal variant has fewer than 3 strict hits;
  `signal: yes` if the degraded variant has at least 3 fewer strict hits than
  the normal one; otherwise `signal: none`. `none` means the measurement could
  not tell a good description from a bad one, so do not quote the hit rate as
  evidence that the descriptions work. The value does not change the exit code.

## How to rerun

- `mrinspect eval` — runs the review evaluation over `-fixtures`
  (default `eval/fixtures`) and writes `-report` (default `eval/REPORT.md`).
- `mrinspect eval -modes single` (any comma-separated subset of `single`,
  `multi`, `reflect`) — restricts the run to the named modes, in order;
  default (flag absent) runs all three.
- `mrinspect eval -retrieval [-store PATH] [-report PATH]` — runs the
  offline retrieval check; requires a store built from the current corpus,
  so run `mrinspect index` first.

In practice, the generation quota (free tier) fits roughly six mode-runs per
day, so fixtures get split across days: e.g. `-fixtures` pointed at a subset
with `-report` set to a separate path per run, then the resulting reports
merged by hand (see the `Merged from two runs:` line in `eval/REPORT.md`).
