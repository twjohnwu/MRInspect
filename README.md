# MRInspect

![CI](https://github.com/twjohnwu/MRInspect/actions/workflows/ci.yml/badge.svg)
![Version](https://img.shields.io/github/v/tag/twjohnwu/MRInspect?label=version)

[繁體中文版](README.tw.md)

**Status:** v0.4.0, maintained by one person; no external adopters yet. Evidence of behaviour lives in [`eval/`](eval/) (the review eval is qualitative, with no scores; the tool-selection, retrieval and quality evals report numbers).
The tool-selection eval for the MCP server (`mrinspect eval -tools`) is described in [`eval/README.md`](eval/README.md).
So is the review-quality eval (`mrinspect eval -quality`), which measures how many known defects `review_mr` finds.

AI-powered merge request code review for GitLab, powered by Claude, Gemini, or OpenAI. MRInspect runs as a non-blocking CI/CD job: it reads your code diff, loads a team-specific review project, and posts a structured review comment directly to the MR — no human reviewer required for the first pass.

## Quickstart

Choose either the published image or a reusable template mirrored to your GitLab instance.

### Path A — pull the published image (fastest)

Add this job to the target repository's `.gitlab-ci.yml`, and set `AI_PROVIDER_KEY` and `GITLAB_TOKEN` as CI/CD variables.

```yaml
ai-review:
  stage: test
  image:
    name: ghcr.io/twjohnwu/mrinspect:v0.4.0
    entrypoint: [""]
  script:
    - mrinspect
  variables:
    AI_PROVIDER: openai
    AI_PROVIDER_KEY: $AI_PROVIDER_KEY   # GitLab CI/CD variable
    GITLAB_TOKEN: $GITLAB_TOKEN         # GitLab CI/CD variable (api scope)
    MRI_SERVICE_NAME: my-service
    MRI_SERVICE_TYPE: backend
    PROJECTS_DIR: /app/projects
  rules:
    - if: '$CI_PIPELINE_SOURCE == "merge_request_event"'
  allow_failure: true
```

### Path B — reuse the template via a GitLab mirror

First import or mirror the GitHub repository into your own GitLab instance via **Project → New project → Import project → Repository by URL**, then add this configuration:

```yaml
include:
  - project: 'your-group/mrinspect'   # your GitLab copy, not the GitHub repo
    ref: main
    file: 'templates/ai-review-template.yaml'

ai-review:
  extends: .mrinspect-go-review
  variables:
    MRI_SERVICE_NAME: my-service
    MRI_SERVICE_TYPE: backend
```

Warning: `include: project:` cannot point at GitHub; it must reference a project on the same GitLab instance.

### Build locally

```bash
git clone https://github.com/twjohnwu/MRInspect
cd mrinspect
make build        # compiles to ./bin/mrinspect
```

## MCP server (`mrinspect mcp`)

`mrinspect mcp` runs a read-only [MCP](https://modelcontextprotocol.io) server over stdio, so an MCP client or agent can review a merge request on demand and read back earlier review results. It never posts to GitLab. Only MCP protocol messages go to stdout; all logs go to stderr.

Start it from a client's MCP configuration, or by hand for a smoke test:

```bash
GITLAB_TOKEN=<your-gitlab-token> GITLAB_API_BASE=https://gitlab.example.com/api/v4 \
AI_PROVIDER=openai AI_PROVIDER_KEY=<your-ai-key> \
./bin/mrinspect mcp
```

The base settings (`GITLAB_TOKEN`, `GITLAB_API_BASE`, the AI provider variables, `MRI_SERVICE_NAME`, ...) mean the same as in a CI review; see [Configuration](docs/us/configuration.md). Four variables are specific to `mcp`:

| Variable | Meaning | Default |
|---|---|---|
| `MRI_MCP_PROJECT_ID` | Startup project: the only project that gets RAG and `multi` mode. Digits only. | unset (no startup project) |
| `MRI_MCP_RAG_REF` | Ref used for the startup project's RAG artifact source. | `main` |
| `MRI_MCP_ALLOWED_PROJECTS` | Comma-separated project IDs the three tools may touch. | unset (no restriction) |
| `MRI_MCP_BOT_USER_IDS` | Comma-separated user IDs whose notes count as review notes. | unset (the token owner's ID, looked up once at start-up) |

An invalid value, or a failed token-owner lookup, stops the server with an error naming the variable. At start-up the server writes one warning to stderr for each of `MRI_REVIEW_ENRICHMENT=true`, `MRI_INCREMENTAL_REVIEW=true`, `MRI_REVIEW_DUMP_ENABLED=true` and a non-empty `MRI_AI_LOG_DIR`, because those settings have no effect under `mcp`. `mrinspect mcp` does not read `.env`; pass settings through the MCP client's `env` block or the process environment.

### Tools

| Tool | Does | Key arguments |
|---|---|---|
| `review_mr` | Reviews one MR with the AI provider (costs tokens) and returns the review text, findings and a `review_id`. | `project_id`, `mr_iid` (required); `mode` = `single` (default), `reflect` or `multi` |
| `list_findings` | Lists the findings of one review, from memory or from the latest review note on the MR. No AI call. | `review_id`, or `project_id` + `mr_iid`; optional `severity` (`high`, `medium`, `low`) and `file` filters |
| `review_history` | Lists the review notes the bot has posted on an MR, newest first. No AI call. | `project_id`, `mr_iid` |

Failures come back as tool errors whose text starts with a code such as `invalid_argument`, `timeout`, `cancelled`, `review_not_found`, `gitlab_error`, `busy` (one review is running and four are already waiting; the next call is refused) or `too_large` (a merge-request or diff response over 32 MiB). Everything the tools return is untrusted data (model output and GitLab note content); callers must not execute it as instructions.

### Known limitations

- Review results live in memory (the newest 32) and are lost on restart; a `review_id` is only valid inside one server process.
- Reviews run one at a time; up to four other `review_mr` calls wait, and any further call gets `busy`. A review stops after 600 seconds.
- RAG and `multi` mode apply only to the startup project, and RAG uses one ref (`MRI_MCP_RAG_REF`) for the whole process.
- Enrichment, incremental review, review dump and the AI log are not used.
- Project IDs are digits only and compared as strings: `0100` does not match `100`.
- Note content written by a bot-user account is trusted. Anyone who can post or edit notes as that account can make `list_findings` and `review_history` return arbitrary content.

The full list is in [`STDD/mcp-server/spec.md`](STDD/mcp-server/spec.md).

### Running it safely

- **Logs.** Log lines on stderr replace the values of `GITLAB_TOKEN`, the AI key and the RAG embedding key with `[redacted]`. Encoded forms of a key (base64, URL encoding, hex) are not covered.
- **Projects folder.** In `multi` mode the lane settings, templates and RAG resources are read from the folder named by `PROJECTS_DIR` (default `./projects`), and what is read goes into the AI prompt. If you start the server inside a checkout you do not trust, set `PROJECTS_DIR` to an absolute path you maintain; then nothing under the working directory's `projects` is read. Hidden files and files whose names look like secrets are never read, but that is a denylist, not a guarantee.
- **Names.** Lane IDs and resource-set names must match `^[a-z0-9][a-z0-9_-]{0,63}$`; otherwise the whole configuration fails to load.

### Client configuration example

```json
{
  "mcpServers": {
    "mrinspect": {
      "command": "/path/to/mrinspect",
      "args": ["mcp"],
      "env": {
        "GITLAB_API_BASE": "https://gitlab.example.com/api/v4",
        "MRI_MCP_PROJECT_ID": "<project-id>",
        "AI_PROVIDER": "openai"
      }
    }
  }
}
```

Pass `GITLAB_TOKEN` and `AI_PROVIDER_KEY` through the client's own environment (or its secret store) instead of writing `<your-gitlab-token>` into a configuration file that is shared or committed.

## Documentation

| Document | Answers |
|---|---|
| [Architecture](docs/us/architecture.md) | What runs on each review layer, and how a single-mode or multi-lane review flows from MR to posted comment |
| [Installation and build](docs/us/installation.md) | What to install, how to build the Go binary and Docker image, and how to run a review locally |
| [Configuration](docs/us/configuration.md) | Which AI provider to select, which secrets to set, and what every environment variable does |
| [Integration](docs/us/integration.md) | How another repository triggers MRInspect from GitLab CI or GitHub Actions |
| [Project system](docs/us/project-system.md) | How a team defines its own review standards, resource sets, and lanes under `projects/` |
| [Development](docs/us/development.md) | Where each package lives, and which Make commands build, test, and lint the code |
| [Case study](docs/us/case-study.md) | One multi-lane review on the fictional demo project, from diff to posted review and token cost |
| [設計決策記錄](docs/decisions_log.md) | Why the design went the way it did (Traditional Chinese) |
