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
| `-interval <duration>` | Minimum time between two requests, e.g. `13s` or `1m`. Needs `-tools` or `-quality`. | `13s` |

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

## Review-quality check

`mrinspect eval -quality` measures how many known defects a review finds. The
case set `eval/quality-cases.yaml` has 12 labelled diffs, stored in
`eval/quality-cases/`: four `planted` (a defect was written in), four
`reverted` (a past fix was undone) and four `control` (the correct version of
one of the others, labelled at the same place). Each diff is reviewed through
the `review_mr` tool of an in-process MCP server, and the returned findings are
compared with the labels. The model is real; the merge request data comes from
the case set, so nothing is read from or posted to GitLab.

```bash
make build
./bin/mrinspect eval -quality
./bin/mrinspect eval -quality -modes single,reflect
```

| Flag | Meaning | Default |
|---|---|---|
| `-quality` | Run the review-quality check. Cannot be combined with `-tools` or `-retrieval`. | off |
| `-modes <list>` | Comma-separated review modes: `single`, `reflect`, `multi`. | `single` |
| `-interval <duration>` | Minimum time between two provider requests, also inside one review. | `13s` |
| `-report <path>` | Report path; must end in `.md`. | `eval/QUALITY.md` |

`-fixtures` and `-store` are ignored with `-quality`. Fixed values: each case is
reviewed 3 times per mode, and the results are kept in
`.mrinspect-eval/quality.jsonl`. The provider, model and key settings are those
of the other eval commands, and a local `.env` is read. No GitLab setting is
needed. The service settings and the projects folder (`PROJECTS_DIR`) shape the
prompt as in a normal review. The command refuses to start when the state file
lies inside the projects folder. Keep the report out of that folder too: a file
added there makes every stored result count as missing.

### Cost and resuming

One mode is 12 cases x 3 runs = 36 reviews. The requests of one mode, when every
review completes:

| Mode | Requests per review | Requests per mode |
|---|---|---|
| `single` | 1 | 36 |
| `reflect` | 2 | 72 |
| `multi` | one per enabled lane of the service's system | 36 x enabled lanes |

Neither a failed request nor a rejected review is retried within a run. A review
is complete only when all its requests succeeded and no file was left out of it.
After 3 incomplete reviews in a row the run stops sending. Reviews go out round
by round: run 1 of every case, then run 2, then run 3.

Every complete review is appended to the state file, and the next run of the
same command sends only what is missing; an incomplete review is sent again from
its first request. On a small daily quota, repeat the command on later days
until it exits 0. A stored result is reused only while all of these are
unchanged:

- the provider and the model;
- the case's `id`, diff, `title` and `description`;
- the service name and type, the output token limit, `MRI_DIFF_PROMPT_SHARE`,
  `MRI_PROMPT_BUDGET_FACTOR` and `MRI_MODEL_LIMITS`;
- the files in the projects folder, except those with a path part that starts
  with a dot.

Changing the labels (`kind`, `pairs_with`, `regions`) sends nothing: stored
findings are scored again each time.

An edit under the projects folder between two days therefore makes the stored
results unusable, and every review is sent again, unless it touches only files
or folders whose name starts with a dot: those are not counted. Leave the folder
alone until the run exits 0.

The command logs JSON lines that show this. Before the first review:

- `"level":"INFO","msg":"quality reviews planned"` with `requested`, `reused`
  and `to_send`, counted in reviews, not requests.
- `"level":"WARN","msg":"stored quality results do not match the current inputs; their reviews will be sent again"`
  with `records` and `changed`, when a review to be sent has a stored result
  made from other settings, case content or projects files. `records` is the
  number of stored records that no longer match; the line states what is
  planned, not what has been sent.

During the run, each provider request that returns an error logs
`"level":"WARN","msg":"quality provider request failed"` with `request` (the
number of the request in this invocation) and `error` (the provider's error,
with the configured credentials redacted). `error` is the first line of the
provider's error, at most 200 bytes, followed by ` …(truncated)` when anything
was cut. The error text is not written to the state file or the report.

### Files and exit code

When every review is complete, the run writes `eval/QUALITY.md` and exits 0.
Otherwise it writes `eval/QUALITY.incomplete.md`, leaves any earlier
`eval/QUALITY.md` untouched and exits non-zero. An invalid case set, an
unreadable state file or an unreadable file in the projects folder ends the run
before any request and without a report. Ctrl-C stops the run and still writes
the incomplete report. With `CI=true` the command refuses to start unless
`MRI_EVAL_ALLOW_CI=true` is set.

### Reading the quality report

The report is in Traditional Chinese, with one group of sections per mode. A
finding matches a label when it names the same file and its line range overlaps
the labelled range; the severity does not matter.

- **Recall** (`整體 recall`): how many labelled defects were found, over all
  complete runs, with separate figures for `planted` and `reverted`.
- **Paired recall** (`配對題 recall`): the same calculation on the defect cases
  that a `control` case points to with `pairs_with`, and no others.
- **Alarm rate** (`警報率`): the same calculation on the `control` cases, where
  the labelled code is correct.
- **Unmatched findings** (`未對上的 finding`): counts by severity. They are not
  false alarms: they can be real problems nobody labelled. Findings without a
  usable line number are counted separately and never match.
- **Per case** (`逐題表`): labels matched in each run. `-` means the run is
  incomplete; `none` means the review returned no structured findings.
- **`signal` line**, decided in this order: `signal: unknown` if a run is
  incomplete, paired recall or the alarm rate has nothing to count, no finding
  has a line number, or a complete run of a `control` case or of a case it
  points to has no structured findings; `signal: none` if paired recall is not
  higher than the alarm rate; otherwise `signal: yes`. `none` means the
  measurement cannot tell defective code from correct code, so do not quote the
  recall. Overall recall takes no part. The value does not change the exit code.

A stored complete run without structured findings (`none` in the per-case
table) on a `control` case, or on a case one points to, keeps the signal at
`unknown`: the run counts as complete, so it is reused and not sent again. To
send it again, remove that run's line (the one with its `provider`, `model`,
`mode`, `case` and `run`) from `.mrinspect-eval/quality.jsonl` and repeat the
command. Remove the line whose `input` value matches the current run's key: a
settings or projects change leaves older lines with other `input` values, and
removing those resends nothing.

### Known limits of the quality check

- The case set is small: with 8 defective cases, one case moves recall by more
  than 10 points. The signal rests on the 4 paired cases and their 4 controls,
  where one case moves either rate by 25 points, and no minimum gap is required,
  so `signal: yes` can come from a single hit. Use the numbers to compare before
  and after a prompt change, not as an absolute score.
- The defective cases without a `control` case count in overall recall only.
  Nothing shows whether a hit there is more than a finding the review would also
  raise on the correct code.
- The model fills in the line numbers and is not told whether they refer to the
  old or the new file, so a correct finding can miss its label. This affects the
  `reverted` cases most.
- Reviews run without retrieval, and `multi` lanes get no resource documents, so
  results can differ from a normal `review_mr` call.
- The built-in prompt templates are not part of what decides reuse. After
  changing one, delete `.mrinspect-eval/quality.jsonl`.
- `reflect` needs readable project settings. Without them it sends one request
  and is never complete. When its second reply is rejected, the first one is
  used and the review still counts as complete.
- A run that is bound to fail still spends up to 3 requests (`single`), 6
  (`reflect`) or 3 x enabled lanes (`multi`; 3 if the lanes cannot be read)
  before it stops.
- The state file has no lock: do not run the command twice at the same time.
- Retries built into a provider's SDK are switched off for
  `AI_PROVIDER=anthropic` only. Another SDK that retries by itself sends more
  requests than listed above.

## How to rerun

- `mrinspect eval` — runs the review evaluation over `-fixtures`
  (default `eval/fixtures`) and writes `-report` (default `eval/REPORT.md`).
- `mrinspect eval -modes single` (any comma-separated subset of `single`,
  `multi`, `reflect`) — restricts the run to the named modes, in order;
  default (flag absent) runs all three.
- `mrinspect eval -retrieval [-store PATH] [-report PATH]` — runs the
  offline retrieval check; requires a store built from the current corpus,
  so run `mrinspect index` first.
- `mrinspect eval -tools [-degrade TOOL] [-interval DURATION] [-report PATH]` —
  runs the tool-selection check and writes `-report` (default `eval/TOOLS.md`).
- `mrinspect eval -quality [-modes LIST] [-interval DURATION] [-report PATH]` —
  runs the review-quality check and writes `-report` (default
  `eval/QUALITY.md`); default mode is `single`.

In practice, the generation quota (free tier) fits roughly six mode-runs per
day, so fixtures get split across days: e.g. `-fixtures` pointed at a subset
with `-report` set to a separate path per run, then the resulting reports
merged by hand (see the `Merged from two runs:` line in `eval/REPORT.md`).
