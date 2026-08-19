# Backlog fix 4 — operator-visible prune lifecycle

**Status:** DONE
**Branch:** `feat/crev-v1`
**Parent:** `4b34836`

Closes the three Important and three Minor findings from
`.superpowers/sdd/backlog-review-3.md`. Durability, dismissed/resolved,
atomic v3 migration, and the GitLab-verified stale-open design are
unchanged.

## `findings_pruned` lifecycle

`findings_pruned` is a fact about **this closed-and-aged pruning
episode**, not a permanent property of the merge request.

- Tombstone sets `findings_pruned=1` and copies `status=published`
  fingerprints into `tombstone_fingerprints` (`INSERT OR IGNORE`).
- `MarkOpen` clears `closed`, `closed_at`, and `findings_pruned`. The
  fingerprint list and `pruned_fingerprints_recorded` stay.
- The next `PruneOlderThan` (`findings_pruned = 0`) copies any
  second-life published fingerprints and drops those rows.

Old identities stay RecoverOnly. A never-published fingerprint still
posts once.

## Reopen proof

`TestMarkOpenClearsFindingsPrunedSoSecondLifeTombstones` and
`TestPublishReopenedAbandonedMergeRequestTombstonesSecondLife`:

1. Publish first-life finding (1 discussion POST).
2. Tombstone (`MarkClosed` + age + `PruneOlderThan`).
3. `MarkOpen`.
4. Publish a new second-life finding (POSTs **2**).
5. Close, age, tombstone again: `PruneOlderThan` returns **1**.
6. No `status=published` rows remain (second-life not stranded).
7. Both fingerprints are in `tombstone_fingerprints`.
8. Republish of the second-life finding does not POST a third
   discussion. A third never-published fingerprint is still `ActionPost`.

## Legacy tombstones (pre-v3)

A migrated `findings_pruned=1` row with `pruned_fingerprints_recorded=0`
still RecoverOnly-all on the first `Decide` / `DecideAndClaim` (no
duplicate). That is logged at Warn (`project`, `mr_iid`,
`recover_only` count). `crev doctor` reports
`store.legacy_tombstones` and the operator SQL:

```sql
SELECT project_path, mr_iid FROM merge_requests
WHERE findings_pruned = 1 AND pruned_fingerprints_recorded = 0;
```

Retirement (does not reintroduce a blind post of a seen identity):

1. **`MarkOpen`:** clears `findings_pruned`, so RecoverOnly-all ends.
   New findings post. First-life identities were never listed, so they
   may be posted again (finite pre-upgrade set; Warn says so).
2. **First `DecideAndClaim` while still closed:** records every
   fingerprint it applied RecoverOnly to, then sets
   `pruned_fingerprints_recorded=1`. Those stay RecoverOnly. A later
   unknown fingerprint is `ActionPost`.

`PruneClosed` of an empty legacy tombstone does **not** set
`pruned_fingerprints_recorded=1` (that would turn fail-safe into
miss→post). A first v3 tombstone with no published rows still records
an empty list (`findings_pruned` was 0, so the published set was
observed).

## Lookup errors

Keep-on-error is unchanged: 401/403/404/unreachable skip that iid and
do not `MarkClosed`. Each skip is a Warn (`project`, `mr_iid`, redacted
`err`). Token-shaped `glpat-` / `gloas-` / `gldt-` / `glptt-` values are
stripped before log. If every lookup in a tick fails, Warn that
stale-open published rows are **not converging**.

**Verdict on bounding growth in a broken deployment:** crev cannot
safely bound it. Pruning unverified state would start `max_age` on a
revoked token or a 404 that is lost access, not closure. Restore GitLab
access or close the merge request in-band (webhook `MarkClosed`).
`crev doctor` `store.stale_open` counts how many open MRs are already
past `max_open_age`.

## Minors

1. `PruneClosed` no longer marks an empty legacy list as recorded.
2. `PruneExpiredVerified` runs closed-and-aged tombstones **before**
   the stale-open GitLab loop, so a 30s deadline on lookups does not
   skip already-aged closed MRs on that tick.
3. `TestPublishNewFindingOnTombstonePostedOnceAfterClaimCrash`: claim
   `ActionPost` on a new tombstone fingerprint, close store, reopen,
   `Publish` — POSTs 2, republish stays 2.

## Corrected claim (fix 3 report)

Closed tombstones on commit `4b34836` also kept second-life
`status=published` rows after a reopen, not only
dismissed/resolved/claimed leftovers plus fingerprint triples. The
all-published fixture numbers (`53 / 20 / 192 / 0`) were accurate.
That hole is closed here.

## Test evidence

```
gofmt -l .                         # empty
go vet ./...                       # clean
CGO_ENABLED=1 go test ./... -count=1
  # all packages ok
CGO_ENABLED=1 go test -race ./internal/store/ ./internal/server/ ./internal/publish/ -count=1
  # ok
CGO_ENABLED=1 go test ./internal/store/ -count=5 \
  -run 'TestDecideAndClaimConcurrentExactlyOnePost|TestConcurrentWritersAllSucceed|TestSQLITEBusySurfacedUnderHeldWriteLock'
  # ok
CGO_ENABLED=1 go test ./internal/server/ -count=5 \
  -run 'TestGoroutineCountReturnsToBaseline|TestWorkersBoundConcurrency|TestSameMergeRequestCoalescesWhileInFlight|TestPanickingJobDoesNotKillWorker|TestFullQueueReturns503|TestCloseWaitsForInFlightReviewBeforeMarkClosed|TestCoalescingSlotsAreEvicted|TestFullQueueDoesNotOrphanPendingFollowUp|TestShutdownWaitsForInFlightStoreOp|TestShutdownAbandonsJobThatIgnoresCancellation|TestCloseTriggeredPruneDoesNotWaitJobTimeout'
  # ok
```

Durability probes re-run (claim-crash, repeated claim, concurrent
decide, claim-then-tombstone, new finding on v3 tombstone, new finding
claim-crash): RecoverOnly stays on tombstone identities; discussion
POSTs stay 1 for deleted threads; a new fingerprint posts exactly once.

Migration matrix: empty/v1/v2 open to v3; v2 tombstone RecoverOnly-all
then retire; v2-then-tombstone posts new; older binary still
`ErrNewerSchema`; missing table at current version still refused.

Twelve-push: **4 discussion POSTs, 33 HTTP**, one POST per fingerprint.
Growth fixture: **merge_requests=53 published_findings=20
tombstone_fingerprints=192 runs=0**.

## Deliberately not changed

- Durability: no sequence of claim, crash, restart, or concurrent
  decide turns a v3 tombstone recovery into a blind post.
- Dismissed never re-posted or unresolved; resolved unresolves only on
  a store-visible regression.
- Design: GitLab-verified stale-open prune; genuinely open MRs keep
  rows; tombstone identity in SQLite.
- Settled tasks 1–22: two SQLite handles, coalescing/dedup, body
  limit, publish overlay, stage order, exit-code contract.
- Five `Action` values; `Decide` remains dry-run; claim-before-GitLab.
- 404 is not mapped to closed.
- Default prune ages 720h; prune budget 30s.
- No new Go dependency; schema stays v3 (no migration).
- Dismissed/resolved/claimed rows still never expire.
