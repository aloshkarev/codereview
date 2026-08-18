# crev — AI Code Review Agent Design

**Status:** approved (2026-08-18)
**Scope:** v1 — diff review of a GitLab merge request plus architectural checks over the blast radius of changed symbols.

## 1. Problem

Existing open-source AI reviewers optimise for latency over rigour. PR-Agent, the
most widely deployed open-source reviewer with GitLab support, makes a single LLM
call per command by design: it pulls the diff, compresses it into one prompt, and
accepts the model's output as the result. That architecture puts the entire
quality burden on the model, so weak local models produce many unverifiable or
hallucinated findings.

`crev` inverts the trade-off. Deterministic analysis produces facts; the model is
used only where static tools are blind; and every model-produced finding must
survive mechanical verification before it reaches a reviewer's screen. The design
target is that a 8B-27B class local model yields fewer false positives than a
frontier model driven by a single-shot prompt.

## 2. Constraints

- Language: Go. Single binary `crev`. Module `gitlab.local/tools/codereview`.
- Target codebases: C, C++, Rust, Go, Python.
- GitLab: self-managed **EE Premium**. Consequences:
  - `artifacts:reports:codequality` (CodeClimate subset) is displayed in the MR
    widget on Free and Premium.
  - `artifacts:reports:sast` is **not** displayed in the MR widget or the changes
    view below Ultimate. On Premium the SAST report is a downloadable artifact
    only. Therefore inline discussions posted through the API are the primary
    reviewer-facing surface, not the SAST widget.
- LLM: OpenAI-compatible endpoint served by vLLM. Structured output via
  `response_format: {"type":"json_schema", ...}`. The `guided_*` request fields
  were removed in vLLM v0.12.0; the fallback is
  `extra_body.structured_outputs.json`.
- Operation modes: local CLI, GitLab CI job, and long-running webhook server —
  all from one binary.
- No hosted/cloud LLM dependency is required for operation.

## 3. Architecture

Seven stages. Each stage is a package with one responsibility and an explicit
input/output contract, so stages are testable in isolation.

### Stage 0 — Ingest (`internal/vcs/*`)

Two sources produce the same `model.ChangeSet`: local `git diff` and the GitLab
MR API. `ChangeSet` carries per-file hunks with both old and new line numbers,
because inline publishing requires `new_line` for added lines and `old_line` for
removed lines. Vendored, generated and binary files are filtered at ingest.

### Stage 1 — Deterministic evidence (`internal/analyzers`)

External analyzers run in parallel with per-tool timeouts: clang-tidy,
clang-format, cppcheck, clippy, rustfmt, go vet, staticcheck, golangci-lint,
ruff, mypy, semgrep. Tools are declared in configuration, not compiled in, so a
new tool needs no code change. Output is normalised through SARIF 2.1.0 where
the tool supports it and through per-tool adapters otherwise. A missing tool is
a skip, never a failure.

These findings are facts. They are published as-is and they also serve as
evidence and as a deduplication filter for model output.

### Stage 2 — Context (`internal/lang`, `internal/context`)

tree-sitter parses changed files and yields the enclosing definition for any
line plus the symbols the hunk defines and references. A repository-wide symbol
index resolves callers and usages of changed symbols, giving a blast radius.

`context.Provider` is an interface. The builtin provider uses tree-sitter and
the index. An MCP provider talks to any MCP server over stdio using the official
Go SDK; the CodeCortex profile calls `cortex mcp start` and uses
`get_patch_context`, `get_api_contract`, `get_impact_graph`, `get_test_context`.
Provider packs carry a freshness label; a stale or unknown label may not be used
to raise a finding's confidence.

Context is packed to a token budget. Long context degrades small models, so the
budget is deliberately tight and per-pass.

### Stage 3 — Triage (`internal/pipeline/triage`)

Each hunk is classified into risk classes (correctness, concurrency, memory and
lifetime, error handling, security, API contract, resource management,
performance). Classification is rule-driven first (language plus syntactic
signals from tree-sitter) and model-assisted only for ambiguous hunks, using the
cheapest role. Triage decides which review passes run, which is what keeps a
multi-step pipeline affordable.

### Stage 4 — Review passes (`internal/pipeline/review`, `internal/rules`)

One pass per (risk class, hunk) with a focused prompt assembled from an embedded
rule pack. The prompt receives the hunk, the enclosing definition, the relevant
context items, and the analyzer findings already known for that region. Output
is constrained to a JSON schema and every finding must cite evidence spans as
`path`, `start_line`, `end_line`, `snippet`.

### Stage 5 — Verification (`internal/pipeline/verify`)

The quality mechanism. In order:

1. **Grounding** — mechanical. Every cited span must exist in the working tree
   and its content must match the cited snippet after whitespace normalisation.
   A finding that cites code that is not there is dropped. No model is consulted.
2. **Scope** — the finding's primary line must be inside the changed lines of the
   diff, otherwise it is demoted to the summary rather than posted inline.
3. **Critic** — a second model call receives the same bounded context and is
   asked to refute the finding, returning `upheld | refuted | uncertain` with a
   reason. Refuted findings are dropped; uncertain findings lose confidence.
4. **Dedup** — findings whose fingerprint or (path, line, category) collides with
   an analyzer finding are dropped, so the model never restates a linter.
5. **Gating** — findings below the confidence threshold are dropped; severity is
   calibrated by category and by whether an analyzer corroborates the region.

### Stage 6 — Aggregation (`internal/pipeline/aggregate`)

Rank by severity, confidence and blast radius; cap per file and per run; write a
summary. Caps exist because a wall of comments is ignored.

### Stage 7 — Publish (`internal/publish`, `internal/report`)

- Inline discussions via `POST /projects/:id/merge_requests/:iid/discussions`
  with a `position` object: `base_sha`, `start_sha`, `head_sha`, `old_path`,
  `new_path`, `position_type: text`, and `new_line` for added lines (`old_line`
  for removed lines; both for unchanged lines).
- One summary note, upserted by a hidden HTML marker so repeated runs update
  instead of appending.
- Commit status on the MR head SHA.
- Artifacts: `gl-code-quality-report.json` (CodeClimate subset) and
  `gl-crev-sast-report.json` (GitLab security report schema).

A SQLite store records fingerprints and created discussion IDs so that a new push
does not repost findings that are already on the MR.

## 4. Report formats

**Code Quality** — JSON array; each object requires `description`, `check_name`,
`fingerprint`, `severity` in `info|minor|major|critical|blocker`,
`location.path` (repository-relative, no `./` prefix) and
`location.lines.begin`. No byte order mark.

**SAST** — object with `scan`, `version`, `vulnerabilities`. Each vulnerability
requires `id`, at least one `identifiers` entry, and `location`. `scan` requires
`analyzer`, `scanner`, `start_time`, `end_time`, `status`, `type`. The schema
`version` is configurable because GitLab validates against the schema vendored in
the running instance; the default is `15.2.1` and it must be confirmed against
the real instance before being trusted.

## 5. Extensibility

- `analyzers.Analyzer` — new static tool via configuration or a Go adapter.
- `context.Provider` — new context source; MCP covers CodeCortex and anything
  else speaking MCP over stdio.
- `internal/rules` — rule packs are embedded YAML: risk class, prompt fragment,
  evidence requirements, severity floor and ceiling.
- `publish.Publisher` — new destination.
- `llm.Client` — new inference backend.

## 6. Testing strategy

- Golden fixtures per language under `test/testdata/fixtures/{c,cpp,rust,go,python}`.
- Analyzer adapters are tested against recorded tool output, never by invoking
  the tool, so the suite passes on a machine without cppcheck, semgrep, ruff,
  mypy, staticcheck or golangci-lint installed.
- GitLab interactions are tested against `httptest` servers with recorded
  payloads.
- LLM interactions are tested against a fake client that returns canned JSON;
  no test performs inference.
- Verification is tested with deliberately ungrounded findings that must be
  dropped.

## 7. Deferred

- Evaluation corpus and precision/recall regression gates. Confidence thresholds
  are therefore tuned by hand in v1.
- Full-repository audit mode.
- Executable verification (build/test/sanitizer runs to confirm a hypothesis).
