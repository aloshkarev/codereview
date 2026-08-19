# Task 22 fix report — review findings on packaging, CI, ingest and SAST

**Status:** DONE
**Branch:** `feat/crev-v1`
**Parent:** `612afb0` (`docs: add packaging, CI template and operator documentation`)

## Findings and what changed

### Important 1 — analyzer `timeout` omitted is 120s

`docs/configuration.md` no longer says omitted/`0` means “no extra timeout”.
It now states omitted / `0` → 120s (`internal/analyzers/exec.go` `defaultTimeout`).
YAML `0` still unmarshals as `Duration(0)`; `execute()` substitutes 120s when
`timeout <= 0`. Neighbouring timeout and limit defaults were re-checked against
`config.Default()` / helpers / client constants (table below). None of those
needed a doc change.

### Important 2 — drop-in CI job could not load config

`deploy/gitlab-ci-template.yml` now:

- passes `--config /work/configs/crev.yaml` (baked into the image)
- sets `CREV_GITLAB_URL: $CI_SERVER_URL` so the including project does not
  inherit the image YAML’s `gitlab.local`

README CI usage and `docs/gitlab-setup.md` mention both. Artifact paths,
`allow_failure: false`, and `entrypoint: [""]` were left as the reviewer
verified.

### Important 3 — `TestContextCanceledMidFlight` flake

Root cause: after cancel, the httptest handler returned with no body; net/http
completed an empty 200. `roundTrip` decoded that body and returned
`llm: decode response: unexpected end of JSON input` because `ctx.Err()` was
only consulted when `http.Client.Do` itself failed (`openai.go` Do-error
branch), not after a successful 200 with a truncated JSON body.

Fix (not a looser assertion, not a retry):

- Handler waits on `r.Context().Done()` and never writes a successful body.
- On JSON decode failure, `roundTrip` returns `fmt.Errorf("llm: %w", ctx.Err())`
  when the caller has cancelled, so the client surfaces `context.Canceled`.

### Minor 1 — README LLM-down always exit 1

README now: planned passes that fail open → incomplete/degraded, exit 1.
A diff with no reviewable hunks is a complete empty report (exit 0) even if
vLLM is down.

### Minor 2 — MCP env redaction

`docs/configuration.md`: non-empty `env` values are treated as secrets and
stripped; child stderr is discarded (`internal/context/mcp.go` `envSecrets` +
`io.Discard`).

### Minor 3 — token role

`docs/gitlab-setup.md` (and README CI usage): scope `api` is necessary but not
sufficient; the token identity needs permission to create MR notes and commit
statuses (typically Developer). A Reporter with `api` still cannot post those.

### Minor 4 — `--diff` and the store

README: `--dry-run` writes nothing. `--diff` never opens the store; a non-dry
`--diff` still writes the three artifact files.

### Confirmed defect: `crev report --format sast` schema version

`newReportCmd` now takes root `--config` flags. For `--format sast` it loads
configuration and uses `cfg.Publish.Artifacts.SASTSchemaVersion`, matching
`crev review` / `publish.WriteArtifacts`. Test:
`TestReportCLISASTHonoursConfiguredSchemaVersion` (config `16.0.0`, emitted
`version` is `16.0.0`, not hardcoded `15.2.1`).

### Confirmed defect: ingest `/changes` → `/diffs`

Migrated. See decision below.

### Confirmed defect: SAST `end_line` omitted at 0

`sastFileLocation.EndLine` no longer has `omitempty`. When `Finding.EndLine`
is 0, the renderer emits `end_line` equal to `start_line` (`positiveLine`),
which is ≥ 1. Test: `TestSASTEmitsEndLineWhenFindingEndLineIsZero`.

## Corrected defaults (code that settles each)

| Field | Documented | Settled by |
| --- | --- | --- |
| analyzer `timeout` omitted / `0` | **120s** (not unbounded) | `internal/analyzers/exec.go` `defaultTimeout = 120 * time.Second`; `execute()` substitutes when `timeout <= 0`. `config.Default()` has no analyzers; YAML zero is `Duration(0)`. |
| `gitlab.timeout` | 30s | `config.Default()` `GitLab.Timeout` |
| `llm.timeout` | 120s | `config.Default()`; client `defaultCallTimeout` in `internal/llm/client.go` |
| MCP `startup_timeout` / `call_timeout` omitted | 15s / 30s | `internal/context/mcp.go` `defaultMCPStartupTimeout` / `defaultMCPCallTimeout` |
| `review.max_findings_per_file` / `total` | 5 / 25 | `config.Default()` |
| `review.max_files_reviewed` / `max_hunk_lines` | 50 / 400 | `config.Default()` |
| triage concurrency / `max_passes` | 4 / 80 | `DefaultTriageMaxConcurrency` / `DefaultTriageMaxPasses` |
| executor concurrency / `pass_timeout` | 2 / 90s | `DefaultExecutorMaxConcurrency` / `DefaultExecutorPassTimeout` |
| verify concurrency / `critic_timeout` | 4 / 60s | `DefaultVerifyMaxConcurrency` / `DefaultVerifyCriticTimeout` |
| architecture `pass_timeout` | 90s | `DefaultArchitecturePassTimeout` |
| `server.job_timeout` | 10m | `DefaultServerJobTimeout` |
| `publish.artifacts.sast_schema_version` | 15.2.1 | `config.Default()` (report CLI now reads this field) |

## CI template fix and out-of-tree run

Template script:

```yaml
crev review --config /work/configs/crev.yaml --project "$CI_PROJECT_PATH" --mr "$CI_MERGE_REQUEST_IID"
```

plus `CREV_GITLAB_URL: $CI_SERVER_URL`.

Image rebuilt: `crev:dev` 1.17GB, `crev 0.1.0-dev (task22-fix)`.

Probe: `docker run --network host --entrypoint "" -w /tmp` with only
`CREV_GITLAB_TOKEN`, `CREV_LLM_BASE_URL`, `CREV_GITLAB_URL`/`CI_SERVER_URL`,
`CI_PROJECT_PATH`, `CI_MERGE_REQUEST_IID`. Cwd `/tmp` had no `configs/crev.yaml`.
GitLab + vLLM were a throwaway mock on `127.0.0.1:19876`.

```
/tmp
no configs/crev.yaml in cwd
running template script
time=... level=WARN msg="analyzer failed" analyzer=semgrep err="analyzer semgrep: exit status 2: "
time=... level=INFO msg="llm complete" role=review model=mock tier=json_schema attempts=1
time=... level=INFO msg="llm complete" role=review model=mock tier=json_schema attempts=1
time=... level=INFO msg="llm schema retry" role=summary attempt=2
<!-- crev:summary -->
# crev review
...
no findings
...
_Generated by crev 0.1.0-dev (task22-fix)_
EXIT:0
```

Config loaded from `/work/configs/crev.yaml`. Ingest used
`GET /api/v4/projects/group%2Fproject/merge_requests/7/diffs?page=1&per_page=100`
(not `/changes`). The job reached LLM review and publish (notes + commit status),
not `open configs/crev.yaml`.

## Flake root cause and `-count=20`

Cause: empty 200 vs `context.Canceled` race after cancel (decode path ignored
`ctx.Err()`). Evidence:

```
CGO_ENABLED=1 go test -race -count=20 ./internal/llm/ -run ContextCanceled
ok  	gitlab.local/tools/codereview/internal/llm	1.049s
```

## `crev report --format sast` schema version

Uses `publish.artifacts.sast_schema_version` from `--config` / `config.Load`.
`TestReportCLISASTHonoursConfiguredSchemaVersion` asserts `16.0.0` from YAML.

## `/changes` versus `/diffs`

**Decision: migrate to paginated `GET .../merge_requests/:iid/diffs`.**

Evidence:

- GitLab REST deprecations: the single-MR **changes** endpoint is deprecated
  in favour of **list merge request diffs**; removal is REST API v5
  (https://docs.gitlab.com/api/rest/deprecations/).
- `/diffs` exists from GitLab 15.7. client-go v2.58.1 already types
  `ListMergeRequestDiffs` / `MergeRequestDiff` with `collapsed` and `too_large`
  (no `Binary` field — local `mrDiff` keeps that JSON key).
- GitLab `lib/api/merge_requests.rb` serves `/diffs` via
  `paginated_diffs(..., { expanded: true })`. Remaining `collapsed: true` or
  `too_large: true` is a truncated file, not a UI-collapse that we can expand
  with `access_raw_diffs` (`access_raw_diffs` is a `/changes` parameter only).
- `/changes` is not paginated; a large MR hits `overflow` after one
  `access_raw_diffs` retry and is undeliverable. `/diffs` pages (`per_page=100`).

**Overflow / truncation hard error still holds.** `/diffs` has no `overflow`
field. The equivalent fail-closed checks are `collapsed` and `too_large` on
each file: ingest returns a nil ChangeSet and
`GitLab truncated the merge request diff; a partial diff cannot be reviewed safely`.
Tests: `TestFetchMergeRequestCollapsedDiffIsHardError`,
`TestFetchMergeRequestTooLargeDiffIsHardError`,
`TestFetchMergeRequestPaginatesDiffs`. Binary still comes from the API flag or
the `Binary files ` prefix.

## Test evidence

- `gofmt -l .` empty; `go vet ./...` clean
- `CGO_ENABLED=1 go test ./... -count=1` — all packages `ok` (output is the
  usual `ok` lines only; no leaked tokens or snippets)
- `CGO_ENABLED=1 go test -race -count=20 ./internal/llm/ -run ContextCanceled` ok
- `TestReportCLISASTHonoursConfiguredSchemaVersion` ok
- `TestSASTEmitsEndLineWhenFindingEndLineIsZero` ok
- Image rebuild + out-of-tree CI script as above

## Deliberately not changed

- Configuration defaults other than the analyzer timeout **effect**
- Environment variable inventory
- Blocking CI job, PEP 668 `pip install --break-system-packages`,
  `WITH_GO_ANALYZERS` / `WITH_RUST_ANALYZERS`
- Multi-stage non-root image, SAST tier caveat, no new Go dependency
- Quality-claim wording, serve project-to-checkout mapping
- `renderReport` empty-schema fallback `15.2.1` (same last-resort as
  `publish.WriteArtifacts`; the CLI report path now passes the config field)
- No Helm / k8s / systemd / changelog / eval corpus
