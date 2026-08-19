# GitLab setup

## Requirements

crev ingest uses paginated `GET .../merge_requests/:iid/diffs`, which
exists from **GitLab 15.7**. `crev doctor` fails `gitlab.api` when the
instance version is older. A runtime 404 on `/diffs` after the merge
request itself was fetched names that same 15.7 requirement instead of
an unexplained not-found.

## Token

Create a project or group access token (or a bot user PAT) with scope
**`api`**. Discussions, notes, and commit statuses all use the GitLab REST
API. `read_api` is not enough. The token’s identity also needs permission
to create merge-request notes and commit statuses (typically **Developer**;
a Reporter identity with `api` still cannot post those).

Set the value in the environment named by `gitlab.token_env` (default
`CREV_GITLAB_TOKEN`). The YAML file stores only that name.

`gitlab.New` refuses an empty URL or an empty token. `crev doctor` fails
`gitlab.token` when the env is unset; `gitlab.api` is SKIP without a token
and FAIL if the token is set but `/api/v4/version` is unreachable, or if
the instance is older than GitLab 15.7.

## CI job

See `deploy/gitlab-ci-template.yml`. The job runs only on
`merge_request_event`, sets `GIT_DEPTH: 0`, and calls

```bash
crev review --config /work/configs/crev.yaml --project "$CI_PROJECT_PATH" --mr "$CI_MERGE_REQUEST_IID"
```

The including project’s working directory does not contain `configs/crev.yaml`.
The template therefore points `--config` at the file baked into the image
and sets `CREV_GITLAB_URL: $CI_SERVER_URL`. An including project that sets
only `CREV_GITLAB_TOKEN` and `CREV_LLM_BASE_URL` (and optionally
`CREV_LLM_API_KEY`) gets a working review job.

`--project` is redundant with `CI_PROJECT_PATH` (the binary already reads
that env when the flag and `gitlab.project` are empty) but makes the job
self-describing.

`allow_failure: false` — the job **blocks** the pipeline on exit 1. Exit 1
is the severity gate or a degraded/incomplete run. Do not change this in
the template by omission; override it in the including project if you want
a non-blocking check.

The image `ENTRYPOINT` is `/usr/local/bin/crev`. The template clears
`entrypoint` so GitLab's shell `script` works.

Point `gitlab.url` (or `CREV_GITLAB_URL`) at the instance the job can
reach. In GitLab CI that is usually `$CI_SERVER_URL`.

### Artifacts

Paths match `config.Default()`:

| File | GitLab reports: key | Widget |
| --- | --- | --- |
| `gl-code-quality-report.json` | `codequality` | Rendered on Free and Premium |
| `gl-crev-sast-report.json` | `sast` | Merge-request SAST widget is Ultimate only. Below Ultimate the file is still an artifact. |
| `crev-report.md` | (paths only) | Download |

This instance is EE Premium: inline discussions plus the commit status
`crev` are the review UX. The SAST report is for download and for
Ultimate widgets.

`--dry-run` / `CREV_DRY_RUN=true` writes **no** artifacts. Do not enable
it in CI if you want the files above.

## SAST schema version

`publish.artifacts.sast_schema_version` default is `15.2.1`. The emitter
requires `^[0-9]+\.[0-9]+\.[0-9]+$` and a non-zero `GeneratedAt`. A
well-shaped version does not prove the running GitLab vendors that schema.

Confirm the **GitLab instance version** (not the schema id itself):

```bash
curl -sS "$CI_API_V4_URL/version"
```

The JSON has `version` and `revision`. Look up which security-report
schema that GitLab release vendors, and set `sast_schema_version` to
match. `crev doctor` with a token prints `gitlab.api version … (revision)`.

If GitLab rejects the report (pipeline warning, invalid security report):

1. Diff the artifact against the schema GitLab expected for that version.
2. Change `publish.artifacts.sast_schema_version` and re-run (`crev review`
   and `crev report FILE --format sast` both read this field).
3. Empty `RuleID` and a non-X.Y.Z version are already rejected by crev
   before upload.

Ingest uses paginated `GET .../merge_requests/:iid/diffs` (GitLab 15.7+
replacement for the deprecated `/changes` endpoint, which is not paginated
and is removed in REST API v5). A file with `collapsed: true` or
`too_large: true` is a truncated diff: ingest hard-errors with a nil
ChangeSet. A partial diff is not reviewed. `/diffs` has no `overflow` field
and no `access_raw_diffs` parameter; pagination is how large merge requests
are delivered in full.

## Webhook (`crev serve`)

1. `export CREV_WEBHOOK_SECRET` to a long random value. Empty is exit 2.
2. Listen: `crev serve --config configs/crev.yaml` (default `:8080`).
3. GitLab project → Settings → Webhooks:
   - URL: `https://crev.example.com/webhook`
   - Secret token: the same value as `CREV_WEBHOOK_SECRET`
   - Trigger: **Merge request events**
4. The process compares `X-Gitlab-Token` in constant time (SHA-256 of both
   sides). Wrong token → 401, nothing enqueued. Body cap 1 MiB → 413.

Handled MR actions: `open`, `update`, `reopen` → review; `close`, `merge`
→ `MarkClosed` + prune. Other object kinds return 200 without work. The
HTTP handler returns before the pipeline (GitLab must not wait for the
LLM). Full queue → 503. Duplicate `(project, iid)` while a job is running
coalesces.

`GET /healthz` returns `{"version":"crev …"}`.

Compose: `docker compose -f deploy/docker-compose.yml up`.

### Project-to-checkout mapping

`crev serve` never reviews a webhook against an implicit working
directory. Resolution, in order (`app.ResolveServeRepoRoot`):

1. `server.projects[<path_with_namespace>]` — that directory.
2. Else if `gitlab.project` equals the webhook project — `"."` (the
   directory the process was started in). This is the single-project case.
3. Else **refuse**. The job does not run tree-sitter, analyzers, or
   publish findings. It logs `review refused` and posts a merge-request
   **note** (not an inline discussion):

   `crev refused this review: no local checkout is configured for project <path>. Map it in server.projects or set gitlab.project to this repository when serving a single checkout.`

The handler still returns 200 so GitLab does not retry-storm a config
error.

Single project:

```yaml
gitlab:
  project: group/myproject   # must match the webhook path_with_namespace
# start crev serve inside that checkout; no server.projects entry
```

Several projects:

```yaml
server:
  projects:
    group/one: /srv/crev/one
    group/two: /srv/crev/two
```

The mapped path is `Stat`'d at job time. A missing directory refuses the
same way. Cloning HEAD with the GitLab token is not implemented.

Keep checkouts current yourself (git fetch in those directories). A stale
tree is reviewed as-is.

### job_timeout versus the pass budget

Default `server.job_timeout` is **10 minutes**. Worst-case review work at
default caps is about **62.5 minutes**. A timeout aborts before publish.
Startup logs a warning when the timeout is below that budget. Raise
`job_timeout` for large merge requests; leaving it at 10m is a hang-kill
for a wedged LLM, not a promise that every pass finishes.

## Limitations

- **Path rename.** Fingerprints include path. Renaming a file produces a
  new fingerprint, so the next publish posts a new inline comment and
  resolves the old discussion. Line shifts on the same path do not.
- **`job_timeout` versus the pass budget** is documented above. The
  default 10 minutes is a hang-kill; the worst-case pass budget is about
  62.5 minutes. Startup warns when the timeout is below that budget.

## Commit status

Name: `crev`. State `failed` when `report.GateFailed` (severity gate or,
by default, degraded). Description includes finding count, passes
completed/planned, and `incomplete` / `degraded` prefixes. Max 255
characters.
