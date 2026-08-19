# Task 22 report — packaging, CI template and operator documentation

**Status:** DONE_WITH_CONCERNS
**Branch:** `feat/crev-v1`
**Parent HEAD:** `ab10886`
**Commit:** `docs: add packaging, CI template and operator documentation`

## Docker build (real)

```
docker build -f deploy/Dockerfile --build-arg VERSION=0.1.0-dev --build-arg COMMIT=ab10886 -t crev:dev .
#24 naming to docker.io/library/crev:dev done
```

Image: `crev:dev`  **1.17GB**  `a4592fd2e4e2`

`pip install` without `--break-system-packages` on `debian:stable-slim`:

```
error: externally-managed-environment
× This environment is externally managed
note: ... override ... by passing --break-system-packages.
```

Dockerfile uses `python3 -m pip install --no-cache-dir --break-system-packages ruff mypy semgrep`. Install succeeded (ruff 0.16.3, mypy 2.3.1, semgrep 1.173.0).

### In-container run

```
$ docker run --rm crev:dev version
crev 0.1.0-dev (ab10886)

$ docker run --rm --entrypoint /usr/bin/id crev:dev
uid=1000(crev) gid=1000(crev) groups=1000(crev)
```

Non-root uid 1000 can write default store and artifact paths (`/work/.crev/state.db`, `/work/crev-report.md`, `/work/gl-code-quality-report.json`, `/work/gl-crev-sast-report.json`): `WRITE_OK`.

### In-container `crev doctor` (exit 1)

```
STATUS  CHECK                   DETAIL
ok      config                  loaded
ok      analyzer:clang-tidy     present at /usr/bin/clang-tidy
ok      analyzer:clang-format   present at /usr/bin/clang-format
ok      analyzer:cppcheck       present at /usr/bin/cppcheck
SKIP    analyzer:clippy         binary "cargo" not found
SKIP    analyzer:rustfmt        binary "rustfmt" not found
SKIP    analyzer:go-vet         binary "go" not found
SKIP    analyzer:staticcheck    binary "staticcheck" not found
SKIP    analyzer:golangci-lint  binary "golangci-lint" not found
ok      analyzer:ruff           present at /usr/local/bin/ruff
ok      analyzer:mypy           present at /usr/local/bin/mypy
ok      analyzer:semgrep        present at /usr/local/bin/semgrep
FAIL    llm                     Get "http://127.0.0.1:8000/v1/models": dial tcp 127.0.0.1:8000: connect: connection refused
FAIL    gitlab.token            CREV_GITLAB_TOKEN is not set
SKIP    gitlab.api              skipped: no token
ok      store                   writable .crev/state.db
ok      tree-sitter             parsed go (1 defs)
```

Honest: default image analyzers present; Go/Rust SKIP; LLM and GitLab token required checks FAIL.

### Analyzers

| In default image | Language-specific image (`WITH_GO_ANALYZERS=1` / `WITH_RUST_ANALYZERS=1`) |
| --- | --- |
| clang-tidy, clang-format, cppcheck, ruff, mypy, semgrep | clippy, rustfmt, go-vet, staticcheck, golangci-lint |

Those ARG images were **not** built in this task.

## CI blocking decision

`allow_failure: false` explicitly. Exit 1 is the severity gate or a degraded/incomplete run; a non-blocking job would present that as pipeline success. Including projects can override.

Artifact paths match `config.Default()` (`crev-report.md`, `gl-code-quality-report.json`, `gl-crev-sast-report.json`). Template also lists the two JSON files under `artifacts.paths` (plan listed only markdown there) so they remain downloadable when `reports:` is ignored.

GitLab Docker executor: template clears `image.entrypoint` because the image ENTRYPOINT is `/usr/local/bin/crev`.

YAML parsed: `ruby -ryaml` on the template and compose file; `docker compose -f deploy/docker-compose.yml config` succeeded.

## Local commands (run, not invented)

```
$ ./bin/crev version
crev 0.1.0-dev (ab10886)

$ ./bin/crev doctor   # exit 1
... FAIL llm connection refused; FAIL gitlab.token; optional analyzers SKIP/ok depending on host PATH ...

$ ./bin/crev review --diff HEAD~1..HEAD --repo . --format markdown   # exit 1
## Incomplete review
0 of 95 planned passes completed (95 failed, 33 dropped).
...
degraded: true incomplete: true
```

`--diff` wrote the three default artifacts (Code Quality contains `crev.review.incomplete`). `gitlab.url` was not required. `llm.base_url` from YAML was (vLLM down → incomplete, not a crash).

`crev serve` with empty `CREV_WEBHOOK_SECRET`: exit 2, `refusing to start with an unauthenticated webhook`.
`crev review` with neither flag: exit 2.
`crev report` on a dry-run JSON report: exit 0, same incomplete markdown.
`crev completion bash`: cobra script emitted.

## Claims checked against the code

| Claim | Source | Result |
| --- | --- | --- |
| Empty complete report exit 0 for every gate including `info` | `ExitCode`, `TestExitCodeEveryGateAndExecutionError` | Documented |
| Degraded/incomplete exit 1 even with `fail_on none` | `ExitCode`; independent of `fail_on_degraded` | Documented |
| `fail_on_degraded` drives commit status only | `FailsCommitStatus` vs `ExitCode` | Documented |
| Incomplete = planned>0 && completed==0 | `pipeline/aggregate.go` | Documented; partial completions are Degraded |
| `--diff` does not require `gitlab.url` | `validateGitLabURL`, Task 20 fix | Documented |
| `Load` always requires `llm.base_url` | `Validate` | Documented |
| Env overrides: five in `applyEnv` plus token/key/secret/`CI_PROJECT_PATH` | `env.go`, `GitLabToken`, `LLMAPIKey`, `SecretEnv`, `ResolveProject` | Documented all |
| Publish pointers omitted=on, explicit false honoured; dry_run value default false | `Publish.InlineEnabled` etc., `publish_test.go` | Documented |
| `inline: false` still resolves gone threads | Task 19 fix | Documented |
| Caps explicit 0 = publish none | `Default` ints | Documented |
| Serve mapping `server.projects` then `gitlab.project==webhook` → `.` else refuse | `ResolveServeRepoRoot`, Task 21 fix | Documented; plan omitted this |
| Stage order architecture before verify | `app.Review` | Documented; plan “seven-stage” / T20 brief order is wrong |
| Structured tiers json_schema → vllm_structured_outputs → extract; `none` skips to extract; schema compile does not fall through | `completeTiers`, `startTier` | Documented |
| SAST schema `^[0-9]+\.[0-9]+\.[0-9]+$`, default 15.2.1, scan.status always success | `report/sast.go` | Documented |
| Artifact filenames | `Default().Publish.Artifacts` | Match CI template |
| Doctor: optional analyzers SKIP; LLM/token/store/tree-sitter required | `app.Doctor` | Matches container output |
| Clippy probed via clippy-driver / `cargo clippy -V` | `checkClippy` | Documented |
| MCP default `cortex mcp start`, enabled false | YAML + `cortex mcp start --help` | Documented |
| Webhook POST `/webhook`, GET `/healthz`, secret env, 10m job_timeout | `server` | Documented |
| Ingest still `/changes` + one `access_raw_diffs` retry | `gitlab/ingest.go` | Documented as current behaviour |
| First unreachable LLM dial circuit-breaks | Task 20 fix | Documented |
| Pointer vs value overlay | Task 10 / helpers | Documented at top of configuration.md |
| `crev report --format sast` ignores config schema version | `cmd/crev/report.go` hardcodes `"15.2.1"` | Defect, reported not fixed |
| Default() vs reference YAML: Default leaves `gitlab.url`/`llm.base_url`/analyzers/server empty | `Default()` | Documented |

## Plan text that was wrong (documented the code)

1. “Seven-stage pipeline” / review→verify→architecture — implemented ingest→analyzers→index→triage→review→**architecture→verify**→aggregate→publish.
2. CI env vars only four names — also `CREV_GITLAB_URL`, `CREV_REVIEW_MIN_CONFIDENCE`, `CREV_STORE_PATH`, `CREV_WEBHOOK_SECRET`, `CI_PROJECT_PATH`.
3. No mention of `crev serve` project-to-checkout mapping — required after Task 21; unmapped webhooks refuse.
4. Implied `gitlab.url` always required — empty is valid for `--diff`.
5. Did not state empty complete report is exit 0 (including `--fail-on info`).
6. Structured-output fallback is **extract**, not config value `none`; `none` is a starting mode.
7. `pip install` as written fails on stable-slim PEP 668; `--break-system-packages` is required.
8. CI `artifacts.paths` listed only `crev-report.md` — Default() also writes the two JSON reports; template paths include all three.
9. Image ENTRYPOINT vs GitLab `script` — template must clear entrypoint.
10. Incomplete vs partial run: Incomplete is 0 completed of N planned; a partial completion is Degraded, not Incomplete. Both exit 1 and both get honesty artifacts when Degraded.
11. `job_timeout` 10m vs ~62.5m worst-case budget — hang-kill, publishes nothing on timeout (Task 21).

## Defects documenting revealed (not fixed)

1. **`crev report FILE --format sast` hardcodes schema `15.2.1`** and does not load `--config` / `publish.artifacts.sast_schema_version`. `crev review` uses the configured version. Documented in gitlab-setup.md.
2. **SAST `end_line` omitted when 0** (`omitempty`) — still true in `sast.go`; known from Task 7 ledger.
3. **GitLab ingest still uses non-paginated `GET .../changes`** (ListMergeRequestDiffs deferred, Task 4). Documented as behaviour, not a feature to be proud of.

## Not verified (said so in the docs)

- Live `curl "$CI_API_V4_URL/version"` against GitLab (no instance here). Documented as the operator check; that endpoint returns GitLab version, not the schema id.
- End-to-end CodeCortex MCP Fetch against a live FalkorDB index. **Command line verified:** `cortex mcp start --help` (stdio default) at `/home/alex/.local/bin/cortex`, matching `crates/cortex-cli` and `configs/crev.yaml`. Stated in extending.md.
- Docker builds with `WITH_GO_ANALYZERS=1` / `WITH_RUST_ANALYZERS=1`.
- Any measured precision/recall (eval corpus deferred). README states that.

## Judgement calls

- **CI blocks** (`allow_failure: false`): matches `ExitCode` honesty; override locally if a warning-only job is wanted.
- **Quality claim:** mechanism only (grounding, critic, dedup, confidence floors); explicitly no measured results.
- **Pointer semantics:** table at the top of configuration.md: omitted pointer = helper default (usually on); explicit `false`/`0` is a different choice or a validation error.
- **CodeCortex:** documented the verified `cortex mcp start` invocation; did not invent flags; cwd called out; enabled false remains the CI default.

## Verification

- `gofmt -l .` empty; `go vet ./...` clean
- `CGO_ENABLED=1 go build ./...` ok
- `CGO_ENABLED=1 go test ./... -count=1` — all packages ok on a second run (see concerns)
- `docker build -f deploy/Dockerfile -t crev:dev .` — real build
- In-container version, doctor, non-root, writable defaults
- CI template + compose YAML parse

## Concerns

1. First `go test ./... -count=1` failed `TestContextCanceledMidFlight` (`decode response: unexpected end of JSON input` vs `context.Canceled`). Re-run of that test and of the whole workspace passed. Pre-existing flake; not changed in this commit.
2. Default image is 1.17GB (clang + semgrep). Expected; still heavy for CI pull.
3. `pip` as root in the Dockerfile warns about venv; `--break-system-packages` is the chosen image-local override.
4. Reference YAML `gitlab.project: group/project` plus serve single-project mapping: operators who forget to change it will refuse real webhooks.
