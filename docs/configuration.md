# Configuration

File: YAML, default path `configs/crev.yaml` (`crev --config`). Loaded by
`config.LoadWithEnv`: `Default()`, then YAML overlay, then environment
overrides, then `Validate()`.

Secrets are never stored here. `gitlab.token_env`, `llm.api_key_env`, and
`server.secret_token_env` name environment variables.

## Pointer versus value

Several overlays use pointer fields (`*bool`, `*int`, `*Duration`,
`*float64`). YAML unmarshals onto `Default()`, so:

| Kind | Omitted in YAML | Explicit `false` / `0` / `0s` |
| --- | --- | --- |
| Pointer `*bool` (publish.inline, store.enabled, review.aggregate.summary_llm, …) | Helper returns the documented default (**on** / **true** for these) | Honoured. `false` means off. |
| Pointer `*int` / `*Duration` with a positive default (triage.max_passes, server.workers, …) | Helper returns the constant (80, 2, 10m, …) | Often a **validation error** so a typo cannot mean “unlimited”. |
| Pointer where zero is meaningful (`verify.dedup_proximity`, `verify.unconstrained_floor`, `verify.min_confidence`) | Helper default (2, 0.8, or `review.min_confidence`) | Honoured. Proximity `0` is same-line only; unconstrained floor `0` disables the extra floor; verify min_confidence `0` is an operator choice, not “use the default”. |
| Value `int` (`max_findings_per_file`, `max_findings_total`) | `Default()` 5 / 25 | **Publish none**, not unlimited. |
| Value `bool` (`publish.dry_run`, `review.critic_enabled`, `gitlab.insecure_skip_verify`) | `Default()` (dry_run false, critic_enabled true, skip_verify false) | The YAML value wins. |

The failure mode for pointers is “I set `inline: false` in my head by
deleting the key”. Deleting the key turns the feature **on**. Write
`inline: false` to turn it off.

`configs/crev.yaml` writes some pointer fields as explicit `true` for
readability. That is the same as omitting them.

## `config.Load` and a local `--diff` run

`Validate()` **always** requires:

- `llm.base_url` non-empty and an absolute `http` or `https` URL
- `llm.timeout` positive
- `llm.structured_output` one of `json_schema`, `vllm_structured_outputs`, `none`
- known `review.fail_on`, confidence in `[0,1]`, unique analyzer names, …

`gitlab.url` may be **empty**. A non-empty value must still be an absolute
`http`/`https` URL. `--mr` / publish call `RequireGitLabURL()`, which
rejects empty.

`Default()` itself leaves `llm.base_url` and `gitlab.url` empty. A file
that omits `llm.base_url` (and does not set `CREV_LLM_BASE_URL`) will not
load.

## Environment overrides

Applied after YAML, before Validate (`internal/config/env.go`):

| Variable | Sets |
| --- | --- |
| `CREV_GITLAB_URL` | `gitlab.url` |
| `CREV_LLM_BASE_URL` | `llm.base_url` |
| `CREV_REVIEW_MIN_CONFIDENCE` | `review.min_confidence` (float; invalid is a load error) |
| `CREV_DRY_RUN` | `publish.dry_run` (bool; invalid is a load error) |
| `CREV_STORE_PATH` | `store.path` |

Not in `applyEnv`, but read by the binary:

| Variable | How |
| --- | --- |
| `CREV_GITLAB_TOKEN` | Default `gitlab.token_env`. The token value. |
| `CREV_LLM_API_KEY` | Default `llm.api_key_env`. |
| `CREV_WEBHOOK_SECRET` | Default `server.secret_token_env`. Empty is a serve startup error. |
| `CI_PROJECT_PATH` | `--mr` project if `--project` and `gitlab.project` are empty. |

## Fields

Order matches `configs/crev.yaml`. **Default** is `config.Default()` or
the helper constant when the field is a pointer omitted from `Default()`.
The reference YAML may set a value that is not in `Default()`; those are
called out.

### gitlab

| Field | Default | Effect |
| --- | --- | --- |
| `url` | empty | GitLab base URL. Empty is valid for `--diff`. Required for `--mr`. Reference YAML: `http://gitlab.local/`. |
| `token_env` | `CREV_GITLAB_TOKEN` | Name of the env var that holds the token. |
| `project` | empty | `path_with_namespace`. Flag `--project` wins, then this, then `CI_PROJECT_PATH`. Also the single-project key for `crev serve` (resolves to `.`). Reference YAML: `group/project`. |
| `insecure_skip_verify` | `false` | Disables TLS verify (logs a warning once). |
| `timeout` | `30s` | HTTP client timeout. |

### llm

| Field | Default | Effect |
| --- | --- | --- |
| `base_url` | empty (`Validate` rejects empty) | OpenAI-compatible base, including `/v1`. Reference YAML: `http://127.0.0.1:8000/v1`. |
| `api_key_env` | `CREV_LLM_API_KEY` | Name of the env var that holds the key. Empty key is allowed if the server does not require one. |
| `timeout` | `120s` | Per-call HTTP timeout (client also uses 120s if this is not positive at construction). Must be positive in YAML. |
| `structured_output` | `json_schema` | Starting constrained-output tier. See [models.md](models.md). |
| `max_retries` | `2` | HTTP retries. `0` is valid (no retries). |
| `default_role` | `review` | Role used when a requested role is missing. Unmapped roles log a fallback. |
| `initial_backoff` | omitted → client `500ms` | Must be positive if set. Explicit `0s` is rejected. |
| `max_backoff` | omitted → client `8s` | Must be positive if set. |
| `schema_retries` | omitted → client `1` | Extra schema-validation attempts after the first. Must be positive if set. |
| `roles.<name>.model` | see below | Required non-empty per named role. |
| `roles.<name>.temperature` | `0` | Must be in `[0, 2]`. |
| `roles.<name>.max_tokens` | role-specific | Prompt completion cap. |
| `roles.<name>.seed` | `1` | Pointer; omitted in a custom role uses client default seed `1`. |
| `roles.<name>.top_p` | omitted | Optional. |

Default roles (`Default()`):

| Role | Model | max_tokens | seed |
| --- | --- | --- | --- |
| `triage` | `Qwen2.5-Coder-14B-Instruct` | 1024 | 1 |
| `review` | same | 4096 | 1 |
| `critic` | same | 2048 | 1 |
| `architecture` | same | 4096 | 1 |
| `summary` | same | 2048 | 1 |

Temperature 0 for all. YAML merge keeps `Default()` roles and overlays
matching keys.

First unreachable dial (`Op==dial`, DNS, `ECONNREFUSED` / `EHOSTUNREACH` /
`ENETUNREACH` / `ENETDOWN`) circuit-breaks the client: later `Complete`
calls return without HTTP.

### analyzers

`Default()` has an empty list. The reference YAML lists the tools below.
Each entry:

| Field | Default if omitted | Effect |
| --- | --- | --- |
| `name` | required | Unique. Duplicate names fail Validate. |
| `command` | required | Binary. Looked up on `PATH`. |
| `args` | empty | `{{.Files}}` expands to one argument per changed file. |
| `languages` | empty = unrestricted | Runs only when the diff names one of these (`c`, `cpp`, `rust`, `go`, `python`). An empty **request** language list (empty diff / unknown extensions) skips every analyzer with `no matching language`. |
| `format` | required at construction | Parser key in `internal/analyzers/adapters.Registry`: `clang-tidy-text`, `clang-format-diff`, `cppcheck-xml`, `clippy-json`, `rustfmt-diff`, `govet-text`, `staticcheck-json`, `golangci-lint-json`, `ruff-json`, `mypy-json`, `sarif`, `format-diff`. Unknown format is a review error. |
| `timeout` | omitted / `0` → 120s (`internal/analyzers.exec` `defaultTimeout`) | Per-run timeout. YAML `0` or a missing field unmarshals as `Duration(0)`; the executor then substitutes 120 seconds. An omitted timeout is **not** unbounded. |
| `optional` | `false` | Missing binary: skip if true; required analyzer failure sets `AnalyzerDegraded`. Reference YAML sets `optional: true` on every shipped analyzer. |
| `env` | empty | Extra `KEY=value` for the child. |
| `work_dir` | empty | Child working directory. |

Reference YAML analyzers: `clang-tidy`, `clang-format`, `cppcheck`,
`clippy`, `rustfmt`, `go-vet`, `staticcheck`, `golangci-lint`, `ruff`,
`mypy`, `semgrep`. Doctor probes clippy via `clippy-driver` or
`cargo clippy -V`, not merely `cargo`.

### context

| Field | Default | Effect |
| --- | --- | --- |
| `max_tokens` | `6000` | Context pack budget passed into review/verify. |
| `providers` | empty in `Default()` | Builtin tree-sitter is always used by `app.Review` even when YAML also lists `type: builtin`. MCP providers with `enabled: true` are added. |

MCP provider fields (reference YAML `codecortex`, **enabled: false**):

| Field | Effect |
| --- | --- |
| `type` | `mcp` or `builtin`. |
| `name` | Required. |
| `command` / `args` / `cwd` | Child process. `cwd` empty uses the crev process cwd. `command` required when `type` is `mcp`. |
| `env` | Child env. Non-empty `env` values are treated as secrets and stripped from notes/logs; child stderr is discarded. |
| `tools` | Deny-by-default allowlist. Mapping entries must name a tool on it. |
| `timeout` | Fallback per-call budget when `call_timeout` is omitted. Must be ≥ 0. |
| `startup_timeout` | Handshake. Omitted → 15s. Explicit `0s` rejected. |
| `call_timeout` | Per tool call. Omitted → 30s. Explicit `0s` rejected. |
| `mapping` | Kind → tool. Default CodeCortex-shaped map is in `internal/context.MCPToolMapping`. |
| `enabled` | Value bool. Reference YAML: builtin `true`, mcp `false`. A missing MCP server degrades to an empty pack + note, not a review error. |

### review

| Field | Default | Effect |
| --- | --- | --- |
| `max_findings_per_file` | `5` | Cap after rank. Explicit `0` publishes none. |
| `max_findings_total` | `25` | Same. |
| `min_confidence` | `0.6` | Floor in `[0,1]`. |
| `fail_on` | `critical` | CLI/CI gate: `none`, `info`, `minor`, `major`, `critical`, `blocker`. |
| `passes` | the eight risk classes | `correctness`, `concurrency`, `memory`, `error_handling`, `security`, `api_contract`, `resource`, `performance`. |
| `critic_enabled` | `true` | Skip the critic when false. |
| `max_files_reviewed` | `50` | Ingest cap (`gitdiff` / GitLab). |
| `max_hunk_lines` | `400` | Large hunks are bounded for review. |

#### review.triage (pointers)

| Field | Omitted | Explicit 0 / false |
| --- | --- | --- |
| `max_passes` | 80 | Rejected (must be positive). |
| `consult_model` | `true` | `false` is fully deterministic rules-only and is **not** a degraded run. |
| `max_concurrency` | 4 | Rejected. |
| `classes.<id>.enabled` | class on | `false` skips that risk class entirely. Unknown class id is a validation error. Pack ids such as `concurrency.go` are not class ids. |

#### review.executor (pointers)

| Field | Omitted | Explicit 0 |
| --- | --- | --- |
| `max_concurrency` | 2 | Rejected. Distinct from triage concurrency: these are long completions. |
| `pass_timeout` | `90s` | Rejected. No pass-level LLM retry; `internal/llm` already retries transport and schema. |

#### review.verify (pointers)

| Field | Omitted | Explicit 0 / false |
| --- | --- | --- |
| `max_concurrency` | 4 | Rejected. |
| `critic_timeout` | `60s` | Rejected. |
| `dedup_proximity` | 2 | `0` = same-line only. Negative rejected. |
| `keep_on_unusable` | `true` (keep, mark Degraded) | `false` drops findings when the critic is unusable or down. |
| `unconstrained_floor` | `0.8` | `0` disables the extra floor for `TierExtract`. Must be in `[0,1]` if set. |
| `min_confidence` | `review.min_confidence` | Explicit `0` is used as the floor. |

#### review.aggregate (pointers)

| Field | Omitted | Explicit false |
| --- | --- | --- |
| `summary_llm` | `true` (role `summary`) | Deterministic fallback, **not** a degraded run. The fallback text is marked. |
| `fail_on_degraded` | `true` | Commit status uses `fail_on` only. CLI exit code still treats degraded as 1. |

#### review.architecture (pointers)

| Field | Omitted | Explicit 0 / false |
| --- | --- | --- |
| `enabled` | `true` | `false` skips the pass (not an error). |
| `max_depth` | 2 | Rejected. |
| `max_callers` | 16 | Rejected. Remaining sites are named as omitted in the prompt. |
| `pass_timeout` | `90s` | Rejected. |
| `layers` | empty = no layering checks | Each layer needs `name`, non-empty `paths`. `may_depend_on` must name declared layers. Intra-layer imports are allowed; listing a layer in its own `may_depend_on` is optional. |

#### review.packs

Map of pack id → overlay. Unknown ids are a validation error. Omitted
entries stay enabled. Pointers: omitted keeps the pack default;
`enabled: false` and `min_confidence: 0` are explicit.

Identifiers (`config.KnownPackIdentifiers`): `correctness`, `concurrency`,
`concurrency.go`, `concurrency.rust`, `memory`, `memory.c`, `memory.cpp`,
`memory.rust`, `error_handling`, `security`, `api_contract`, `resource`,
`performance`, `architecture`.

Lookup prefers `class.language` when that pack exists and is enabled,
else the agnostic class pack. Disabling `concurrency.go` does not skip
Go concurrency review; disable both `concurrency.go` and `concurrency`.

`severity_cap`: `info`, `minor`, `major`, `critical`, `blocker`.

### publish (pointers except dry_run and artifacts)

| Field | Omitted | Explicit false |
| --- | --- | --- |
| `inline` | on | No new/updated inline comments. Existing threads for findings still in the report stay open; threads for findings that disappeared are still resolved; new findings go to the summary note. |
| `summary` | on | Skip the summary note. |
| `commit_status` | on | Skip the `crev` commit status. |
| `dry_run` | `false` | Value bool. Also `CREV_DRY_RUN`. |

`publish.artifacts`:

| Field | Default |
| --- | --- |
| `dir` | `.` |
| `codequality` | `gl-code-quality-report.json` |
| `sast` | `gl-crev-sast-report.json` |
| `markdown` | `crev-report.md` |
| `sast_schema_version` | `15.2.1` (must match `^[0-9]+\.[0-9]+\.[0-9]+$`) |

`--diff` writes these three files and does not call GitLab. `--mr` writes
them and then publishes. `--dry-run` writes none of them.

SAST `scan.status` is always `success` (GitLab's enum). Honesty goes in
`vulnerabilities` and `scan.messages`.

### store (pointers)

| Field | Omitted | Explicit |
| --- | --- | --- |
| `enabled` | `true` | `false` skips opening the database. |
| `path` | `.crev/state.db` | Required non-empty when enabled. Overridden by `CREV_STORE_PATH`. |
| `busy_timeout` | `5s` | Must be positive if set. |
| `prune.max_age` | `720h` | Closed merge requests after `MarkClosed`. Published finding rows are dropped; their fingerprints are kept in `tombstone_fingerprints`; dismissed, resolved, and stuck claimed rows stay forever (they never expire — there is no store-visible state in which those human decisions are dead). `findings_pruned` is an episode flag: a later `MarkOpen` (reopen webhook) clears it so a re-abandoned merge request can be tombstoned again, including second-life published rows. The merge-request row is kept as a tombstone so comments cannot be duplicated later. Must be positive if set. |
| `prune.max_open_age` | `720h` | Open merge requests with `last_seen_at` older than this are checked against GitLab. Closed or merged on HTTP 200 are marked closed and then follow `max_age`. Still-open ones keep their finding rows. Unreachable, unauthenticated, or 404 GitLab keeps the rows (404 is not closed) and logs a Warn per skipped lookup; if every lookup in a tick fails, Warn that stale-open published rows are not converging. crev cannot bound that growth without pruning unverified state — restore the token or close the merge request in GitLab. In-flight `claimed` findings are never deleted. Close-triggered prune is capped at 30s, same as the hourly ticker. Closed-and-aged tombstones run even if the stale-open pass hits that deadline. |

Pre-v3 databases that already had `findings_pruned=1` migrate with `pruned_fingerprints_recorded=0`. Those leftover tombstones RecoverOnly every missing fingerprint (no duplicate) and log a Warn. `crev doctor` reports `store.legacy_tombstones`. Reopening the merge request, or one `DecideAndClaim` that records the fingerprints it saw, retires RecoverOnly-all so later new findings can post. Fingerprints seen under the fail-safe stay RecoverOnly (no blind post).

Operator SQL:

```sql
SELECT project_path, mr_iid FROM merge_requests
WHERE findings_pruned = 1 AND pruned_fingerprints_recorded = 0;
```

`PruneExpired` runs from `crev serve` (close/merge and an hourly ticker),
not from `Open`.

### server (pointers)

Not set in `Default()`; helpers supply constants when omitted.

| Field | Omitted | Explicit 0 |
| --- | --- | --- |
| `addr` | `:8080` | Must be `host:port` if set. |
| `secret_token_env` | `CREV_WEBHOOK_SECRET` | Env that holds the webhook secret. |
| `workers` | 2 | Rejected. |
| `queue_size` | 32 | Rejected. Full queue returns 503. |
| `shutdown_grace` | `60s` | Rejected. After this wait, in-flight jobs are cancelled and the server waits the same duration again. A job that still ignores cancellation is logged (project and `mr_iid`) and shutdown returns; the store is left open until process exit. |
| `job_timeout` | `10m` | Rejected. Hang-kill, not a promise every pass finishes. Default triage 80 × executor concurrency 2 × 90s plus architecture 90s plus verify 60s is about an hour. A timeout publishes **nothing**. Startup warns when `job_timeout` is below that budget. Raise it for large MRs. |
| `projects` | empty | Map `path_with_namespace` → local checkout. See [gitlab-setup.md](gitlab-setup.md). |

`ReadHeaderTimeout` is set in process and is not configurable.

### log

| Field | Default | Effect |
| --- | --- | --- |
| `level` | `info` | `debug`, `info`, `warn`, `error`. Unknown → info. `--log-level` overrides. |
| `format` | `text` | `json` selects JSON slog; anything else is text. |

## Validation highlights

- Analyzer names unique; MCP mapping tools must be on `tools`.
- Pack and triage class identifiers are closed sets.
- Explicit `0` on most concurrency/timeout pointers is rejected.
- `llm.schema_retries` / backoffs: explicit `0` rejected; omit them for defaults.
- `max_retries: 0` is valid.
