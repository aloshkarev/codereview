# crev

`crev` is an AI code-review agent for GitLab merge requests. It runs local
static analyzers, asks a local OpenAI-compatible LLM (typically vLLM) to
review the diff under embedded rule packs, verifies those findings, and
publishes them as inline discussions, a summary note, a commit status named
`crev`, and GitLab CI artifacts.

It is meant to run next to the GitLab instance, not as a SaaS. Small local
models are usable because the quality mechanism is in the pipeline, not in
the model: every LLM finding has to quote the diff, an adversarial critic
can drop it, analyzer duplicates are collapsed, and low-confidence items
are gated. That is a design, not a measured result. There is no evaluation
corpus yet; that work was deferred. Do not read the rest of this document
as a claim about precision or recall.

## Pipeline

The order actually implemented (`internal/app.Review`):

```
ingest → analyzers → index → triage → review → architecture → verify → aggregate → publish
```

| Stage | What it does |
| --- | --- |
| ingest | GitLab merge-request diff (`--mr`) or local `git diff A..B` (`--diff`). `GET .../diffs` is paginated. A file with `collapsed` or `too_large` is refused: a partial diff is not reviewed. |
| analyzers | Optional configured tools. A missing binary is a skip. An empty language list on the diff skips every analyzer (`no matching language`). |
| index | Tree-sitter definitions for the checkout (callers, impact, enclosing definition). |
| triage | Which (hunk, risk class) pairs become review passes. Rules first; the cheap model only for uncertain classes unless `consult_model` is false. |
| review | Bounded LLM passes (default concurrency 2, 90s each). Empty findings from a pass is success. |
| architecture | One pass per merge request, before verify, so its findings are grounded. |
| verify | Deterministic grounding, optional critic, linter dedup, confidence floors. |
| aggregate | Rank, cap, summary. Copies degraded/incomplete onto the report. |
| publish | Artifacts always (unless `--dry-run`). GitLab inline/summary/status only for `--mr`. |

`--diff` never talks to GitLab. `--mr` GETs the merge request even with `--dry-run`; dry-run skips the store, artifact writes, and publish HTTP.

## Quality mechanism

Four checks sit between a model completion and a published finding. They
are why a 14B coder model is in the default config; they are not a
substitute for an eval.

1. **Grounding.** A finding must quote a compact span of the cited range
   (changed line for most packs). Hallucinated snippets that do not appear
   in that range are dropped. Residual: a short quote of a real added line
   can still survive.
2. **Adversarial critic.** Role `critic` tries to refute survivors. A
   usable refute (with a counter-span) drops the finding. If the critic is
   unusable or down, the default is to keep the finding and mark the run
   **degraded** (`keep_on_unusable` omitted/true). `critic_enabled: false`
   skips this step.
3. **Deduplication.** Analyzer and LLM findings that match by fingerprint,
   or by proximity plus claim, collapse. The LLM finding is kept when it
   adds a well-formed distinct CWE or structurally extra spans.
4. **Confidence gating.** Pack, `review.min_confidence` (default 0.6), and
   optional `review.verify.min_confidence`. Findings produced without a
   constrained JSON schema (`TierExtract`) get an extra floor of 0.8
   unless `unconstrained_floor` is set. Non-fresh context never raises
   confidence or severity.

A run that reviewed only part of the planned work is honest about it:

- **Incomplete** means planned passes > 0 and completed == 0.
- **Degraded** means triage, review, verify, architecture, a required
  analyzer, or incompleteness failed open.
- Both set `report.Degraded` / `report.Incomplete` as applicable. Markdown
  gets an `## Incomplete review` banner; Code Quality and SAST include a
  synthetic `crev.review.incomplete` item. The process exits **1**.
- A complete run with no findings exits **0**, including `--fail-on info`.
  An empty report is below every severity gate.

## Requirements

- Go 1.26, `CGO_ENABLED=1` (tree-sitter grammars are C).
- GitLab **15.7 or newer** for merge-request ingest (`GET .../diffs`).
  `crev doctor` reports the requirement against an older instance.
- A configuration file. `config.Load` always requires `llm.base_url` (an
  absolute `http` or `https` URL). `gitlab.url` may be empty for a local
  `--diff` run; `--mr` requires it.
- Secrets are environment variables named by the config, never stored in YAML.

## Install

```bash
make build    # writes bin/crev
make test
make image    # docker build -f deploy/Dockerfile -t crev:dev
```

`crev version` prints `crev <version> (<commit>)`. Unstamped builds are
`crev 0.1.0-dev (unknown)`.

## Commands

| Command | Purpose |
| --- | --- |
| `crev version` | Version string. |
| `crev review --mr IID` | Review a GitLab merge request and publish. |
| `crev review --diff A..B` | Review a local two-dot git range. Writes artifacts; no GitLab. |
| `crev doctor` | Probe config, analyzers, LLM, GitLab token/API, store, tree-sitter, enabled MCP. Exit 1 if a required check fails. Optional analyzers and MCP are SKIP, not FAIL. |
| `crev report FILE --format markdown\|codequality\|sast` | Re-render a stored JSON report. |
| `crev serve` | GitLab webhook listener (`POST /webhook`, `GET /healthz`). |
| `crev completion` | Cobra-generated shell completion. |

Global flags: `--config` (default `configs/crev.yaml`), `--log-level`
(`debug`, `info`, `warn`, `error`; default from `log.level`).

`crev review` flags: `--project`, `--mr`, `--diff`, `--repo` (default `.`),
`--dry-run`, `--format` (`text`, `json`, `markdown`; default `text`),
`--out`, `--fail-on` (`none`, `info`, `minor`, `major`, `critical`,
`blocker`; default from config). `--mr` and `--diff` are mutually
exclusive; omitting both is exit 2.

`crev serve` flags: `--addr`, `--workers`, `--queue-size` (override
config). Refuses to start if the webhook secret env is empty (exit 2).

## Quick start (local review)

From a git checkout, with `configs/crev.yaml` pointing `llm.base_url` at a
reachable OpenAI-compatible endpoint:

```bash
make build
./bin/crev doctor
./bin/crev review --diff HEAD~1..HEAD --repo . --format markdown
```

`gitlab.url` is not required for `--diff`. `llm.base_url` is required.
If the LLM is down, planned passes that were scheduled fail open: the report
is marked incomplete/degraded, artifacts are written, and the process exits 1.
A diff with no reviewable hunks is a complete empty report (exit 0) even if
vLLM is unreachable — nothing was planned, so nothing failed.

`--dry-run` runs the same pipeline and writes nothing (no store, no
artifacts, no publish HTTP). `--diff` never opens the store; a non-dry
`--diff` still writes the three artifact files.

Artifacts written for a non-dry `--diff` (defaults):

- `crev-report.md`
- `gl-code-quality-report.json`
- `gl-crev-sast-report.json`

## CI usage

```yaml
include:
  - project: group/codereview
    file: /deploy/gitlab-ci-template.yml

variables:
  CREV_IMAGE: registry.example.com/crev:dev
```

The template defines `crev_review`, merge-request pipelines only,
`GIT_DEPTH: 0`, `allow_failure: false`. It passes
`--config /work/configs/crev.yaml` (baked into the image) and sets
`CREV_GITLAB_URL` from `$CI_SERVER_URL`. Set `CREV_GITLAB_TOKEN` (api
scope; the token identity needs permission to create MR notes and commit
statuses, typically Developer) and point `CREV_LLM_BASE_URL` at vLLM. See
[docs/gitlab-setup.md](docs/gitlab-setup.md).

## Webhook usage

```bash
export CREV_WEBHOOK_SECRET=...   # required, empty is exit 2
export CREV_GITLAB_TOKEN=...     # api scope
./bin/crev serve --config configs/crev.yaml
```

GitLab → project webhook → `http://crev-host:8080/webhook`, trigger
Merge request events, secret token = `CREV_WEBHOOK_SECRET`. Actions
`open`, `update`, `reopen` enqueue a review; `close` and `merge` mark
the store row closed. The handler returns before the pipeline runs.

**Project-to-checkout mapping is required.** `crev serve` will not review
an unmapped project against the process working directory. Configure
`server.projects` or, for a single repository, set `gitlab.project` to
that path and start the process inside the checkout. Details:
[docs/gitlab-setup.md](docs/gitlab-setup.md).

Compose: `docker compose -f deploy/docker-compose.yml up --build`.

## Configuration and further docs

- [docs/configuration.md](docs/configuration.md) — every field, default
  from `config.Default()`, pointer-versus-value semantics.
- [docs/gitlab-setup.md](docs/gitlab-setup.md) — token, webhook, SAST
  schema, serve mapping.
- [docs/models.md](docs/models.md) — role-to-model assignment and
  structured-output tiers as the client implements them.
- [docs/extending.md](docs/extending.md) — analyzers, rule packs, context
  providers, CodeCortex MCP.

Reference YAML: [configs/crev.yaml](configs/crev.yaml).

## Exit codes (`crev review`)

| Code | When |
| --- | --- |
| 0 | Complete run, not degraded, max finding severity below `--fail-on`. A complete empty report is 0 for every gate, including `info`. |
| 1 | Finding meets or exceeds the gate, **or** `Degraded` / `Incomplete`. Degraded is never 0, including `--fail-on none`. |
| 2 | Usage, config, or execution error (both/neither `--mr`/`--diff`, unknown `--fail-on`, load/validate failure). |

`review.aggregate.fail_on_degraded` (default true) drives the GitLab
commit status. The CLI exit code treats degraded/incomplete as 1
regardless of that flag.

## Image

Default `deploy/Dockerfile` runtime (debian:stable-slim, user `crev` uid
1000, `ENTRYPOINT ["/usr/local/bin/crev"]`) includes clang-tidy,
clang-format, cppcheck, ruff, mypy, and semgrep. clippy, rustfmt, go vet,
staticcheck, and golangci-lint need `docker build --build-arg
WITH_GO_ANALYZERS=1` and/or `WITH_RUST_ANALYZERS=1`.
