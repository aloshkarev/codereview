# crev SDD progress ledger

Plan: docs/superpowers/plans/2026-08-18-crev-ai-reviewer.md
Branch: feat/crev-v1

Task 1: complete (commits 0b84628..0ab9437, review clean)
  Minor deferred to final review: cobra unknown-command detection uses substring match (cmd/crev/main.go:45-50);
  obs.NewLogger untested; consider Duration.Duration() helper.
  Controller decision: review.fail_on vocabulary is none|info|minor|major|critical|blocker (confirmed).

Task 2: complete (commit d0505db, review clean)
  Controller decisions carried forward:
    - verification asks "is primary line an added line" -> FileChange.AddedNewLines
    - publisher asks "may I comment at this new line" -> FileChange.HasNewLine / HunkForNewLine
    - config timeouts are config.Duration; convert with time.Duration(cfg.X.Timeout)
  Minor deferred to final review: HasNewLine godoc, .C->LangC undocumented,
  NormalizeCode lacks a braces-inside-string test.

Task 3: complete (cf168d2 + d08ce32 + 80e6f1b; two review rounds)
  Reviewer hand-traced hunk line numbers against multi_lang.diff -- correct.
  Fixed: git-quoted paths (C-style + octal escapes) at all four header sites;
  header token scan now requires full-line consumption before short-circuiting the " b/" fallback.
  Minor deferred to final review: TestParseMultiLang does not assert []Line;
  gitShowPrefix buffers whole blob before the 1 KiB generated check;
  deleted generated files are never marked generated.

Task 4: complete (44b5e1b + de93729; one review round + fix)
  Controller decisions carried forward:
    - client-go v2.58.1: GetMergeRequestChanges is deprecated AND its *MergeRequest has no
      Changes field, so ingest calls GET .../changes via NewRequest/Do. Migration to
      ListMergeRequestDiffs (paginated) is DEFERRED -- document it in Task 22.
    - overflow: retry once with access_raw_diffs=true, then hard error with nil ChangeSet.
      Never review a truncated diff.
    - Binary is set only from evidence (API flag or "Binary files " prefix).
  WAVE 0 COMPLETE (tasks 1-4).

Task 5: complete (878b24c, review Approved)
  Reviewer read the concurrency structure hazard-by-hazard: no unsynchronised writes,
  semaphore released on panic path, timeout wraps context.DeadlineExceeded.
  WAVE-1 CLEANUP MUST-FIX (do not lose): internal/analyzers/exec.go execute() treats
  runCtx.Err() != nil as failure even when cmd.Run() returned nil, so a run finishing
  just before the deadline is reported as a timeout and its findings are discarded.
  Wrap the context error only when runErr != nil.
  Wave-1 cleanup nice-to-have: exit-status errors not in the %w chain (no errors.As to
  *exec.ExitError); runCommand test helper backfills res.Err/res.Analyzer and masks a
  mandated invariant; cap tests depend on dd.

Task 6: complete (d128420 + 1c829dd; one review round + fix)
  Reviewer verified fixture fidelity against each tool's real documented format
  (ruff snapshots, staticcheck formatters doc, cppcheck RNG, clippy cargo JSON, golangci Issue).
  Fixed: cppcheck XML comes on stderr (explicit per-adapter stream preference, not heuristic);
  clang-tidy note/remark folded into the preceding finding's Description instead of becoming
  findings; Registry() gained clang-format-diff and rustfmt-diff keys so formatter identity
  survives (configs/crev.yaml points at them); relative paths escaping the root are dropped;
  cppcheck errors with no <location> are dropped.
  Carried forward: analyzer findings always have Category "analyzer" -- Task 15 dedup must key
  on rule id, not category. go vet has no severity concept -> minor.
  Wave-1 cleanup nice-to-have: wrapFormat strings differ from registry keys; JSONL scanners
  other than clippy keep the 64 KiB bufio default; dead wrapFormat call after sarif Diagnostics.

Task 7: complete (dd4f20a + 91295cf; one review round + fix)
  Reviewer checked the emitted JSON against GitLab's real security-report schema
  (identifier minLength 1, name maxLength 255, solution 7000, version pattern X.Y.Z,
  location has no required array). Fixed: empty RuleID and a non-X.Y.Z schema version and a
  zero GeneratedAt now return errors instead of producing an artifact GitLab silently rejects;
  reviewer talked me out of a shared placeholder rule id because GitLab tracks a vulnerability
  by its primary identifier and a placeholder would collapse all of them into one issue.
  Wave-1 cleanup must-fix APPLIED by controller (commit follows this line in git log):
  exec.go no longer reports a deadline when the command itself succeeded.
  Still open (final review): wrapFormat strings vs registry keys; 64 KiB scanner default in
  non-clippy JSONL adapters; exit-status errors not in the %w chain; SAST end_line omitted
  when 0 (docs call it mandatory for location fingerprint tracking, schema does not).
  WAVE 1 COMPLETE (tasks 5-7).

Task 8: complete (1cc3ead + 90acede + da2d77d; one review round + two fixes)
  Verified environment facts (measured, reusable): go-tree-sitter v0.25.0, tree-sitter-c v0.24.2,
  cpp v0.23.4, go v0.25.0, python v0.25.0, rust v0.24.2, indirect mattn/go-pointer v0.0.1.
  Module paths exclude bindings/go; import paths include it.
  Grammar corrections found against the plan's guesses: C++ inline methods are function_definition
  with field_identifier (not field_declaration); Rust trait methods are function_signature_item;
  Go type aliases are type_alias (not type_spec).
  Fixed: parser free-list is panic-safe via a single withTree helper (defer release, then defer
  tree close -- ordering is load-bearing); out-of-line C++ methods (incl. nested qualifiers);
  enum/type-alias captures for C, C++, Rust and Go.
  Accepted limitations (documented in code): int ns::free_fn() is indistinguishable from
  Class::method in the syntax tree and is classified as a method with the qualifier in Receiver;
  C file-scope pointer/array declarators not extracted; include guards look like macros.
  Open (final review): EnclosingDefinition picks innermost by line span, not AST parentage;
  Parse/Tree.Close panics themselves remain uninjectable without a production seam.

Task 9: complete (b62040b + d1447d4; see task-9-report.md / task-9-fix-report.md)
  Builtin Provider, Index, PackItems, Multi. Freshness worst-of. No MCP yet.

Task 10: complete (commit ccea5d3 + 4d3f376; see task-10-report.md / task-10-review.md / task-10-fix-report.md)
  Optional MCP context provider; CodeCortex is a config profile, not a hard dependency.
  Fetch degrades to an empty pack + note + FreshnessUnknown with a nil error when the
  server is missing, slow, unallowlisted, or returns an error. Freshness is parsed
  pessimistically (absent/garbage/warming → unknown; worst-of within one response).
  SDK: github.com/modelcontextprotocol/go-sdk v1.7.0; Transport is one-shot so
  reconnect builds a new CommandTransport (injected transports fail the second Connect
  and then degrade). Default mapping: definitions→get_patch_context, callers/impact→
  get_impact_graph, tests→get_test_context, api_contract→get_api_contract.
  All dispatch tool names confirmed in cortex-mcp. find_all_usages exists but is a stub
  and is not on the default allowlist.
  Review CHANGES_REQUESTED then fixed: CommandTransport TerminateDuration bounded to
  400ms (Fetch hung-child 5.15s → 551ms, no leftover process); isBrokenSession matches
  EOF / closed pipe / net.ErrClosed; env secrets redacted from item strings and child
  stderr; NewMCP timeout tests; reconnect Close errors logged/folded; handshake mutex
  documented (held across I/O, not single-flighted); double wrap on tool errors removed;
  original MCP test count corrected 19 → 20.

Task 11: complete (commit ea9a19c + c60355f; see task-11-report.md / task-11-review.md / task-11-fix-report.md)
  OpenAI-compatible vLLM client with three-tier structured output (json_schema →
  structured_outputs.json → extract), schema validation at every tier, CompleteJSON[T],
  role fallback, pinned temperature 0 / seed 1, httptest-only. vLLM docs confirm both
  response_format.json_schema and extra_body→top-level structured_outputs.json;
  guided_* removed in v0.12.0. Send json_schema.strict=true (OpenAI; omitted in vLLM
  examples). HTTP 408 not retried (dispatch). yaml.v3 merges roles onto Default().
  Review fix: 400/422 schema-compilation vs unknown-parameter (fail closed on
  ambiguous bodies); extract resumes after an invalid leading brace; Usage.CompletionsByTier
  aggregate; Fake validates when Schema is set; truncated JSON is *SchemaError;
  failed HTTP no longer bumps UnknownCalls; body drained after 16 MiB cap.

Task 13: complete (commit c710218; see task-13-brief.md / task-13-report.md)
  Embedded rule packs + prompt templates. Taxonomy owned here (8 classes).
  13 packs (8 agnostic + 5 language-specific). Lookup falls back class.lang → class.
  Config review.packs enable/disable + severity_cap/min_confidence pointers; unknown
  IDs rejected. Rendering via text/template + context.PackItems; byte-identical.
  JSON-Schema stays in llm.Validate subset (no minimum/maxItems). T12 (triage) next.

Task 13 fix: complete (see task-13-review.md / task-13-fix-report.md)
  Review CHANGES_REQUESTED (8 Important, 4 Minor). Fixed: llm.Validate gained
  inclusive minimum/maximum and array maxItems (confidence [0,1], findings
  maxItems=5); severity enum clipped per pack cap at load and on Apply;
  security split into injection (2 spans) vs secret/TLS (1 redacted span);
  memory.c example contained; memory declines Python in the prompt (Lookup
  stays total); two-site packs min_spans=2; crev.yaml documents that
  disabling concurrency.go still runs agnostic concurrency; pack boundaries
  and named analyzer overlaps trimmed; critic+summary templates shipped;
  budget test asserts each marker; LoadFrom FS test asserts map-FS identity;
  memory.rust interior-mutability example added.

Task 12: complete (see task-12-brief.md / task-12-report.md / task-12-fix-report.md)
  Triage stage: rules first, cheap model only for uncertain classes (error-handling
  present-but-not-swallowed; exported body with callers). Python never gets memory.
  performance only on loop / batch-packet / lock+I/O. Skip reasons recorded per class.
  LLM failure degrades to rules+uncertain-as-select and marks Plan.Degraded.
  consult_model: false is deterministic, not degraded. Pass cap ranks (linter, class
  weight, blast, size) and records drops on both Plan.Dropped and Decisions (rank key
  included). review.triage pointer overlay; unknown class rejected. Byte-stable plan;
  -race clean on pipeline+config+rules. Signals match whole identifiers from a hunk
  fragment parse (comments/strings/docstrings excluded). RenderTriage Considered lists
  only uncertain classes. Review follow-up fixed Important 1–7 and Minor 1–4.

Task 14: complete (commit 8325a61; see task-14-brief.md / task-14-report.md)
  Review-pass executor: bounded concurrency (default 2), per-pass timeout (90s),
  panic isolation, no pass-level retry. Outcomes ok|schema_invalid|timeout|
  cancelled|error|panic|dropped. Empty findings is ok. Run returns nil on
  total LLM failure with note "0 of M planned passes completed". Confidence
  unchanged; non-fresh marked on Finding.ContextFreshness; TierExtract recorded
  as Unconstrained. Severity clamped to pack ceiling only. Caps left to T16.
  -race clean on pipeline+config.

Task 14 fix: complete (commit f3794e2; see task-14-review.md / task-14-fix-report.md)
  Review CHANGES_REQUESTED (1 Important, 8 Minor). Fixed: unparseable severity
  is dropped not coerced, counted on PassRecord.DroppedFindings, and the pass
  is schema_invalid (Degraded, failed note) so it cannot look like a clean
  empty review; cancel test asserts cancelled only; determinism covers reverse
  order and random delay; concurrency peak asserted on blocking, fail-fast,
  panic, and cancel (measured peak 2/2/2/2 vs bound 2); all-fail asserts
  Degraded; pass failure reasons copied to State.Notes and ReviewRun.Notes;
  caller deadline is timeout not error; disk enclosing path tested; mixed
  Fetch freshness uses exported context.WorseFreshness.
  Contract note for T16/T19: T15 and T16 share State so they can read
  ReviewRun; T19 consumes report.Report, which has no ReviewRun field — T16/T20
  must copy Degraded and the C-of-M note onto Report or an all-fail run can
  publish as a quiet success.

Task 15: complete (commit 68cdec1; see task-15-brief.md / task-15-report.md)
  Verification stage: deterministic grounding (NormalizeCode + compact
  substring of the cited range only; security shape B is one span containing
  "***"), adversarial critic (role critic, shipped templates; usable refute
  drops; unusable/unavailable keep by default and set Degraded), linter dedup
  (fingerprint then proximity+claim, keep LLM when it adds CWE or extra
  spans), gating (pack/review/verify floors; unconstrained extra floor 0.8;
  non-fresh never raises confidence or severity). Survivors replace
  State.LLM, recorded on VerifyRun. Rejections never silent.
  -race clean on pipeline+config. Residual: a correctness hallucination
  that quotes a real changed line survives grounding; only a usable critic
  refute stops it.

Task 15 fix: complete (commit 980408e; see task-15-review.md / task-15-fix-report.md)
  Review CHANGES_REQUESTED (2 Critical, 4 Important, 6 Minor). Fixed:
  shape B is a matching one-span (verbatim or valid redaction), not a
  "***" marker — bare "***" / "db.Query(q)***" rejected, TLS-off
  verbatim survives; 6-rune floor + token-bounded compact match reject
  "0"/"i"/"="/"{"/"=0"/"s[i]"; trailing ";" / leading "+" / smart quotes
  normalised without reopening the floor; usable refute requires a
  counter-span and stores a capped scrubbed critic reason; dedup CWE
  only when well-formed, different, and titles fail Jaccard, extra
  spans only when structurally beyond the analyzer; out-of-diff filtered
  from rejections; hallucination/dedup/critic-degraded/unconstrained
  tests now guard the named properties.
  Residual: shortest surviving hallucination is a 6-rune token-bounded
  quote of an added line (xs[i]=) plus an upholding critic; one-span
  verbatim security quotes are shape B and reach the critic.

Task 15 fix follow-up: commit 9602d55. Short call openings (eval(,
  exec(, open(, gets() ground below the 6-rune floor when they are
  ident≥4 plus "(" and token-bounded at the cited line. Too-lenient
  fragments unchanged.

Task 16: complete (commit 1296f70; see task-16-brief.md / task-16-report.md)
  Aggregation: lexicographic rank (severity, milliconfidence, blast,
  path, line, fingerprint, rule id, title). Per-file then total caps;
  explicit 0 publishes none. Summary under role "summary"; LLM error
  or summary_llm:false uses a marked deterministic fallback. Degraded
  / incomplete / capped state is copied onto report.Report (T19 only
  sees that object). Renderers emit honesty: Markdown banner, Code
  Climate / SAST / SARIF synthetic crev.review.incomplete (SAST scan
  status stays success). Default fail_on_degraded=true so all-fail
  cannot be CI success. ExceedsGate remains findings-only.
  -race clean on pipeline+report+config.

Task 16 fix: complete (commit 045757a; see task-16-review.md / task-16-fix-report.md)
  Review APPROVED (0 Critical, 0 Important, 6 Minor). Fixed: Markdown
  table follows Rank; Rank tail adds Origin then Description; State.Notes
  no longer duplicates upstream; TriageDropped is visible without failing
  the gate; SAST scan.messages carries a warn; tests now guard fallback
  honesty, all four artifacts, equal-item ranking, and byte-identical
  renderers. Mandated ranking/cap/gate/SAST-status decisions unchanged.

Task 17: complete (see task-17-brief.md / task-17-report.md)
  Architectural pass, once per MR. New pack `architecture` (role
  architecture); does not reuse api_contract. Classes: api-break and
  contract-drift (LLM, two spans: changed symbol + index-confirmed
  caller in another file); layer-violation (deterministic analyzer,
  origin analyzer, major/1.0). Unfalsifiable coupling/SoC claims
  dropped as unfalsifiable_claim. T14 runJobs reused. T15 extended
  for out-of-changeset architecture paths; fabricated callers rejected
  as caller_site_not_in_index. Stale/partial/unknown index skips LLM;
  nil index skips the pass. KindAPIContract absence degrades. WAVE 3
  COMPLETE (tasks 12-17).
  -race clean on pipeline+rules+config.

Task 17 fix: complete (see task-17-review.md / task-17-fix-report.md)
  Review CHANGES_REQUESTED (1 Critical, 5 Important, 4 Minor). Fixed:
  substance gate (bind both spans + checkable relation, not rule-id
  allowlist); segment layer matching; intra-layer allowed by default;
  Rust crate:: / pub use mapped to layer paths; nil-index architecture
  callers rejected as index_unavailable; ReviewRun/LLM additive;
  critic hunk from a changed-file evidence span. Import forms that
  caused false findings first, then the missed Go/Python/Rust/C forms.
  importlib and cfg/ifdef-gated imports left as misses. Probe table
  all rejected. -race clean on pipeline+rules+config.

Task 18: complete (see task-18-brief.md / task-18-report.md)
  SQLite store for publish idempotency. modernc.org/sqlite kept (avoids a
  second C library beside tree-sitter). Schema v1: merge_requests,
  published_findings, runs, schema_version. DecideAndClaim is BEGIN
  IMMEDIATE: post / update / skip / resolve / reconcile. Claim before
  GitLab; confirm after. Absent findings → resolve (T19). Prune is
  explicit and refuses open MRs. No snippets persisted.
  -race clean on store+config. Concurrent DecideAndClaim: exactly one post.

Task 18 fix: complete (commit 3646afb; see task-18-review.md / task-18-fix-report.md)
  Review CHANGES_REQUESTED (0 Critical, 3 Important, 5 Minor). Fixed:
  crash-after-post then finding gone is reconcile (marker search), not
  resolve with empty ids; RecordPublished rejects empty GitLab ids
  (ErrEmptyGitLabIDs) so the next decide is reconcile not skip-forever;
  T19 contract is package + action godoc (claim before GitLab, confirm
  after; every body embeds FingerprintMarker). AST guard is per-query;
  ten concurrent writers use distinct fingerprints; ClaimedAt exported;
  Open errors if a required table is missing at current schema version;
  twelve-run rows 11–12 include resolve D/E. -race clean on store+config.

Task 19: complete (see task-19-brief.md / task-19-report.md / task-19-fix-report.md)
  GitLab publisher: inline discussions, summary note, commit status
  `crev`, Code Quality/SAST/Markdown artifacts. DecideAndClaim before
  HTTP; all five actions including both reconcile sub-cases; every
  created body embeds FingerprintMarker. Added line sends new_line only;
  removed line sends old_line only (JSON position, httptest-asserted).
  400 line-not-in-diff is per-finding skip; 401/403/429/5xx fatal;
  line-not-in-diff detected as status==400 plus line_code/diff tokens,
  never 429. Sequential posts. Honesty on summary + status description;
  GateFailed (not findings-only ExceedsGate) for status state. Publish
  *bool overlay omitted=on. -race clean on publish+config. Workspace
  tests pass.
  Review CHANGES_REQUESTED then fixed: failed inline placement (400
  line-not-in-diff, other per-finding create failures, never-eligible,
  demotion, inline:false) is listed under Not posted inline with the
  title in the recorded note body; demotion does not resolve; rename
  old_path comes from ChangeSet; snippet fences longer than any backtick
  run; inline:false still resolves gone threads. Twelve-push still 33
  HTTP / 4 discussion POSTs / one POST per fingerprint.

Task 20: complete (see task-20-brief.md / task-20-report.md)
  CLI: crev review / doctor / report. Assembly in internal/app; cmd owns
  flags and exit codes. Stage order: ingest → analyzers → index → triage
  → review → architecture → verify → aggregate → publish (architecture
  before verify, following T17 comments not the brief). Degraded/incomplete
  exit 1. Doctor: optional analyzers and MCP; required LLM/token/store/
  tree-sitter. report.Report round-trips via snake_case JSON tags.
  Gaps fixed at producers: GeneratedAt, AnalyzersSkipped, JSON tags,
  RepoRoot after GitLab ingest, doctor MCP type filter.
  -race clean on app. Workspace tests pass. Real doctor exit 1 on this
  machine (LLM refused, no GitLab token). Real --diff run: 0/75 passes
  (reviewer count; implementer had 86), incomplete, exit 1. SIGINT aborts
  promptly.

Task 20 fix: complete (commit 23262a2; see task-20-fix-report.md)
  Review CHANGES_REQUESTED (0 Critical, 6 Important, 7 Minor). Empty
  MaxSeverity is below info so `--fail-on info` on a clean empty report
  exits 0. Dead LLM: first unreachable dial (Op==dial / DNS /
  ECONNREFUSED) circuit-breaks; remaining passes fail without HTTP.
  No-model --diff: 0.795s / 1 refused (was 67s / 158). GeneratedAt
  owned by aggregate only. Empty request languages skip analyzers.
  `--fail-on CRITICAL` normalised before work. gitlab.url optional
  for --diff; required for --mr. Gaps 1–3 have committed tests.
  -race clean on app. Workspace tests pass.

Task 21: complete (see task-21-brief.md / task-21-report.md)
  Webhook server: `crev serve` with X-Gitlab-Token (constant-time), 1MiB
  body cap, project-path/iid validation, bounded queue, per-MR coalesce,
  panic isolation, 10m job timeout. Handler returns before the pipeline
  (live curl 200 in 0.57ms). Empty secret is startup exit 2. close/merge
  MarkClosed; PruneExpired on those events and hourly; MarkOpen on
  reopen. Shared parser/LLM/GitLab; two store handles (prune + publish).
  Goroutine baseline after 40 jobs: PASS. -race clean on server.
  Workspace tests pass. Live curl: 200 / 401 / 413; hostile 400.
  Concerns: two SQLite handles, 10m vs worst-case pass budget, reviews
  the local checkout (`.`), in-memory dedup.

Task 21 fix: complete (see task-21-fix-report.md)
  Review CHANGES_REQUESTED (1 Critical, 4 Important, 6 Minor). Webhook
  jobs resolve a checkout via server.projects or gitlab.project==webhook
  (cwd); unmapped projects refuse, log, and post a note — never index
  another tree. Exploit before: discussionPosts=3 pwned snippet posted;
  after: discussionPosts=0. Coalesce slots deleted when idle (80 MRs →
  0). Full-queue follow-up is 503, not a forgotten pending. Shutdown
  waits for workers.Wait after grace cancel; store MarkOpen after 40ms
  grace succeeded. PruneExpired also deletes stale-open rows (max_open_age,
  skip claimed). job_timeout stays 10m; startup warns vs worst-case
  budget. Added behavioural token, real leak (5→5 goroutines, 32→32
  FDs), and merge MarkClosed tests. -race server+app; -count=5
  concurrency/leak tests; workspace tests pass.

Task 22: complete (see task-22-report.md)
  Packaging: deploy/Dockerfile (multi-stage, non-root uid 1000, ENTRYPOINT crev),
  deploy/gitlab-ci-template.yml (allow_failure: false), deploy/docker-compose.yml,
  README + docs/{configuration,gitlab-setup,models,extending}.md, Makefile image targets.
  Image crev:dev built (1.17GB); in-container version/doctor/non-root/writable defaults verified.
  pip on debian:stable-slim needs --break-system-packages (PEP 668). Default image:
  clang-tidy/clang-format/cppcheck/ruff/mypy/semgrep; Go/Rust analyzers SKIP.
  Documented code over plan where they diverged (serve mapping, exit codes, env
  overrides, extract tier, Load requires llm.base_url, pointer overlay).
  Defects reported not fixed: crev report SAST schema hardcoded 15.2.1;
  SAST end_line omitempty; GitLab /changes ingest still not ListMergeRequestDiffs.
  CodeCortex: `cortex mcp start` verified via --help, not a live Fetch.
  Concern: TestContextCanceledMidFlight flaked once then passed.

Task 22 fix: complete (see task-22-fix-report.md)
  Review CHANGES_REQUESTED (0 Critical, 3 Important, 4 Minor) plus two
  confirmed defects the docs commit correctly deferred.
  Analyzer timeout omitted/0 is 120s (exec.go defaultTimeout), not unbounded.
  CI template passes --config /work/configs/crev.yaml and sets
  CREV_GITLAB_URL from $CI_SERVER_URL. Out-of-tree container run from /tmp
  with only documented variables reached the review (EXIT:0), not config load.
  Flake: empty 200 decode ignored ctx.Err(); client now returns context.Canceled.
  CGO_ENABLED=1 go test -race -count=20 ./internal/llm/ -run ContextCanceled ok.
  crev report --format sast reads publish.artifacts.sast_schema_version.
  Ingest migrated to paginated GET .../diffs (GitLab 15.7+; /changes deprecated,
  removed in REST v5). collapsed/too_large remain a hard error (overflow
  equivalent). SAST end_line emitted (min 1) when Finding.EndLine is 0.
  gofmt/vet clean; CGO_ENABLED=1 go test ./... -count=1 ok.

PLAN COMPLETE: tasks 1–22 (including review-fix rounds) are done.

Backlog fix: complete (see .superpowers/sdd/backlog-fix-report.md)
  Three deferred defects after the twenty-two tasks.
  Defect 1: PruneStaleOpen keeps a merge_requests tombstone (findings_pruned)
  and deletes finding/run rows. DecideAndClaim returns reconcile, not post.
  E2E: discussion POSTs 1 before prune, 1 after (GET discussions recovered
  the marker). Growth: 40 stale + 5 live + 8 closed-aged → 45 MR rows, 20
  finding rows, 0 runs. Twelve-push still 4 POSTs / 33 HTTP.
  Defect 2: after ShutdownGrace, cancel, wait one more grace, then log
  project/mr_iid and leave the store open. Hung job no longer blocks Run.
  Defect 3: doctor FAILs gitlab.api below 15.7; diffs 404 names 15.7.
  Residual limitations (rename fingerprint, 10m vs ~62.5m job_timeout)
  re-documented. -race store+server+publish; -count=5 concurrency tests.

Backlog fix 2: complete (see .superpowers/sdd/backlog-fix-2-report.md)
  Stale-open prune asks GitLab; still-open MRs keep finding rows; closed
  ones MarkClosed then tombstone after max_age. Tombstone never expires.
  RecoverOnly miss does not post. Dismissed/resolved rows survive prune.
  Reconcile lists discussions once per Publish. Growth: 53 MR / 20 findings
  / 0 runs. Twelve-push still 4 POSTs / 33 HTTP. GitLab 401 fail-safe.

Backlog fix 3: complete (see .superpowers/sdd/backlog-fix-3-report.md)
  Tombstone identity persisted in tombstone_fingerprints (schema v3).
  RecoverOnly survives claim, crash, restart, and a second DecideAndClaim;
  a deleted discussion is not posted twice. A genuinely new finding on a
  tombstone posts once. 404 is fail-safe (not closed). Close-prune capped
  at 30s; stale loop stops on ctx.Err(). Dismissed/resolved never expire;
  growth is live published rows plus leftover human-decision rows plus
  fingerprint triples (53 MR / 20 findings / 192 fps / 0 runs). Twelve-push
  still 4 POSTs / 33 HTTP. v2 databases migrate and open. The sticky
  findings_pruned / silent lookup / silent legacy-tombstone holes are
  closed in fix 4 (the growth paragraph omitted second-life published
  rows after reopen).

Backlog fix 4: complete (see .superpowers/sdd/backlog-fix-4-report.md)
  findings_pruned is an episode flag: MarkOpen clears it; a reopened then
  re-abandoned MR tombstones second-life published rows. Legacy pre-v3
  RecoverOnly-all is Warn-logged and retired on MarkOpen or after one
  DecideAndClaim records the fingerprints it saw. Lookup 401/404 is
  Warn-logged (token redacted); a fully failing tick Warns that stale-open
  rows are not converging. crev cannot bound that growth without pruning
  unverified state. PruneClosed no longer records an empty legacy list.
  Closed-aged tombstones run before the stale-open GitLab loop. New-finding
  claim-crash on a tombstone posts once. Twelve-push 4/33. Growth 53/20/192/0.

## Project status

All twenty-two plan tasks and the four backlog fix rounds are complete.
The no-duplicate and no-override-a-human invariants hold on the sequences
probed (claim, crash, restart, concurrent decide). Schema v3 migrates
atomically; an older binary refuses a newer schema.

Residual limitations an operator must know:

- Dismissed, resolved, and stuck claimed finding rows, and the
  `merge_requests` tombstone row, never expire.
- Stale-open published rows whose GitLab lookup never returns 200
  `closed`/`merged` stay until a close webhook or a restored token;
  crev will not prune unverified state. Doctor `store.stale_open` and
  prune Warns make that visible.
- Pre-v3 leftover tombstones RecoverOnly-all until reopen or one
  recorded DecideAndClaim. Reopen of a legacy tombstone may re-post a
  first-life finding (no fingerprint list). Doctor
  `store.legacy_tombstones` names them.
- Default prune ages remain 720h. Serve still uses two SQLite handles.
- `job_timeout` default 10m is below the worst-case pass budget.

What remains before this runs against a real merge request: a live
GitLab 15.7+ project, a token that can read MR state and post
discussions, and (for `crev serve`) a mapped checkout. No further store
invariant work is outstanding from this review.








