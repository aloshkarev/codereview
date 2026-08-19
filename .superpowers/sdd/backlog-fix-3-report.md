# Backlog fix 3 — durable tombstone identity

**Status:** DONE
**Branch:** `feat/crev-v1`
**Parent:** `4ba137b`

## Where the tombstone distinction lives

It lives in SQLite, not on the in-memory `Decision`.

When a merge request is tombstoned, every `status=published` fingerprint
is copied into `tombstone_fingerprints` and
`merge_requests.pruned_fingerprints_recorded` is set to 1. Published
finding rows are then dropped as before. `Decide` / `DecideAndClaim`
re-read that table on every call and set `Decision.RecoverOnly` when
the fingerprint is a recorded tombstone identity — whether there is no
row yet **or** a `status=claimed` row with empty GitLab ids.

That is why the bit survives a crash, a restart, and a repeated
`DecideAndClaim`. The first claim still writes the crash-shaped claimed
row; the next decide no longer treats that row as “never posted.”

Miss→post remains only for a crash-shaped claim whose fingerprint was
**never** recorded as published (including claim-then-prune of an
unconfirmed `ActionPost`).

A v2 database that already had `findings_pruned=1` and no fingerprint
list migrates with `pruned_fingerprints_recorded=0`. Those legacy
tombstones still RecoverOnly every missing fingerprint (fail-safe: no
duplicate). Tombstones created after the migration record the list.

## Crash proof

`TestPublishDeletedDiscussionDoesNotRepostAfterClaimCrash`:

1. Publish one finding (1 discussion POST).
2. Delete the discussion in the mock.
3. Tombstone (`MarkClosed` + `PruneOlderThan`).
4. `DecideAndClaim` only (`action=reconcile recoverOnly=true`).
5. Close the store (process death before confirmation).
6. Re-open the same database and `Publish`.

Discussion POSTs stay **1**.

## Repeated-claim proof

`TestPublishDeletedDiscussionDoesNotRepostAfterRepeatedClaim` and
`TestDecideTombstoneRecoverOnlySurvivesSecondClaim`: two
`DecideAndClaim`s on the claimed row, then `Publish`. RecoverOnly stays
true. POSTs stay **1**.

`TestDecideClaimThenTombstoneIsCrashReconcile`: an unconfirmed
`ActionPost` claim that prune later tombstones around is still
`recoverOnly=false` (miss may post). Unchanged and correct.

## New finding on a tombstoned merge request

`ActionPost`, exactly once.

`TestDecideNewFindingOnPruneTombstonePosts`,
`TestPublishNewFindingOnTombstonePostedOnce`: old finding posted (1
POST), tombstone, new fingerprint published → POSTs **2**; republish
stays 2. RecoverOnly miss still `ConfirmDismissed` only for fingerprints
that were published before the tombstone.

## Migration

Schema v3 (Task 18 contract: append-only `migrations` slice):

- `tombstone_fingerprints(project_path, mr_iid, fingerprint)` PK + FK
- `merge_requests.pruned_fingerprints_recorded INTEGER NOT NULL DEFAULT 0`

A database written by v2 opens, migrates, and behaves:

- `TestMigrateFromV2AddsTombstoneFingerprints` — table and column present,
  `schema_version=3`
- `TestOpenV2TombstoneDatabaseDoesNotPostUnknownFingerprint` — pre-existing
  v2 tombstone (published rows already gone, no list) stays RecoverOnly
- `TestOpenV2ThenTombstonePostsNewFinding` — v2 DB with live published
  rows, migrate, tombstone, new fingerprint is `post`
- `TestMigrateFromV1AddsFindingsPrunedColumn` still reaches current
  version

## 404 and fail-safe matrix

404 is an error, not closed. `MergeRequestState` no longer maps
`StatusNotFound` to `"closed"`. A 404 cannot distinguish deletion from
lost access, a renamed project, or a transferred project, so it must
not start the `max_age` clock.

| Lookup result | Store behaviour | Test |
| --- | --- | --- |
| `lookup == nil` | keep rows | `TestPruneStaleOpenWithoutLookupKeepsFindings` |
| Error (unreachable / 401 / 403 / empty body / **404**) | skip that iid; findings kept; not `MarkClosed` | `TestPruneStaleOpenLookupErrorKeepsFindings`; `TestPruneStaleOpenLookup404KeepsFindings`; `TestMergeRequestState401IsError`; `TestMergeRequestState404IsError` |
| 200 `opened` | keep every finding row | `TestPruneStaleOpenVerifiedKeepsStillOpen` |
| 200 `closed` / `merged` | `MarkClosed`; findings kept until `max_age` | `TestPruneStaleOpenVerifiedMarksClosedWhenGitLabSaysClosed` |

Absence as closure requires HTTP 200 with `closed` or `merged`.

## Close-prune bound

Close-triggered prune uses the same 30s budget as the hourly ticker
(`Server.pruneBudget()`, overridable as `Config.PruneTimeout` in tests).
`PruneStaleOpenVerified` returns when `ctx.Err() != nil` instead of
`continue` on every lookup error.

`TestPruneStaleOpenStopsWhenContextDone`: 5 stale iids, cancel after
the first lookup → `lookup_calls=1`, `context.Canceled`.

`TestCloseTriggeredPruneDoesNotWaitJobTimeout`: blocking GitLab lookup,
`JobTimeout=3s`, `PruneTimeout=80ms` → close worker finished in under
500ms (not the job timeout).

## Dismissed and resolved rows never expire

There is no store-visible state in which they are genuinely dead.
Expiring them would require seeing that the GitLab discussions themselves
are gone, and this design does not list discussions at prune time. A
forgotten dismissed row becomes RecoverOnly (or, for a new fingerprint
list miss, a post); a forgotten resolved row can unresolve on a later
update. They stay.

**Growth consequence, stated plainly:** live MRs keep published finding
rows (team-sized). Closed tombstones keep, for the life of the process:

1. one cheap `merge_requests` row per unique iid ever closed-and-aged
   (~100–300 B plus index; at 10k unique iids/year × 10 years ≈ 40 MB)
2. one `tombstone_fingerprints` triple per published-then-tombstoned
   fingerprint (this fixture: **192** = 48 tombstoned MRs × 4 findings)
3. every `dismissed`, `resolved`, and stuck `claimed` finding row on
   those tombstones (larger: fingerprint, path, discussion ids, SHA).
   They grow with unique human decisions / crash claims, not with every
   finding ever posted, and they do **not** converge to live MRs only.

**Correction (backlog-fix-4):** the list above was incomplete on this
commit. After `MarkOpen`, `findings_pruned` stayed 1, so a later
closed-and-aged prune skipped the MR. Second-life `status=published`
rows therefore also stayed on a reopened-then-reclosed tombstone, not
only dismissed/resolved/claimed leftovers plus the fingerprint list.
The all-published fixture numbers themselves (`53 / 20 / 192 / 0`)
were accurate (that fixture never reopens). See
`.superpowers/sdd/backlog-fix-4-report.md`.

Run rows still converge to 0. All-published fixture:
`merge_requests=53 published_findings=20 tombstone_fingerprints=192 runs=0`.

## Updated godoc (binding contract)

Quoted from `ActionReconcile` / `DecideAndClaim` in
`internal/store/decide.go`:

> RecoverOnly is derived from persistent store state, not from whether
> this DecideAndClaim inserted the claimed row. A claimed row with
> empty GitLab ids on a tombstone identity is still RecoverOnly after
> a crash, a restart, or a second DecideAndClaim. Miss→post stays
> only for a crash-shaped claim whose fingerprint was never recorded
> as published (including a pre-prune ActionPost claim that prune
> later tombstoned around).

> A fingerprint that was never published on this merge request is
> ActionPost even when findings_pruned=1.

> A second call (or a call after a crash that claimed but never
> confirmed) re-derives RecoverOnly from persisted tombstone
> fingerprints; it must not turn a tombstone recovery into a post.

## Corrected claims (from backlog-fix-2-report)

1. RecoverOnly miss never posts — **true after this fix**, including
   after the claim is on disk and after a crash/re-open. Previously
   false on the claimed-row retry path.
2. Finding rows converge to live MRs only — **false**. Published rows
   on live MRs do; dismissed/resolved/claimed on tombstones and
   `tombstone_fingerprints` do not. On this commit, second-life
   `status=published` rows after a reopen also stayed (sticky
   `findings_pruned`; see the growth correction above). The
   all-published fixture numbers themselves are accurate.
3. Still-open GET `/discussions` — asserted **`== 0`** (was “unchanged”).
   `-v`: `GET /discussions=0`.
4. Never-published on a tombstone — **posts once**. The still-open path
   was already correct; the closed-tombstone path no longer dismisses
   a first-seen fingerprint.

## MarkClosed after list vs MarkOpen

Reachable on the hourly prune loop (not in the coalescing slot):
`listStaleOpen` then sequential lookups; a review can `MarkOpen` after
the iid was listed. If GitLab then returns 200 `closed`/`merged`, prune
`MarkClosed` under a live worker. Newly set `closed_at=now` does not
tombstone until `max_age` (default 720h). A live MR gets `MarkOpen` on
the next review well before that. A 404 no longer starts that clock.
Left as-is: benign, not a duplicate-comment hole.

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

Twelve-push: **4 discussion POSTs, 33 HTTP, one POST per fingerprint**.
Reconcile GET delta for 8 findings remains **1**. Dismissed still
survives prune, line shift, severity change, disappear-and-return,
tombstone and reopen (unchanged tests).

## Deliberately not changed

- What review 2 verified correct: dismissed survival on every probed
  route; prune cannot delete a claim; reconcile 8→1 GET; twelve-push
  4/33; still-open skip and single-Publish deleted-discussion GET==1.
- Design direction: GitLab-verified stale-open prune; genuinely open
  MRs keep their rows.
- Settled tasks 1–22: two SQLite handles, coalescing/dedup, body
  limit, publish overlay, stage order, exit-code contract.
- Five `Action` values; `Decide` remains dry-run; claim-before-GitLab.
- Default `job_timeout` 10m; default prune ages 720h.
- Hourly ticker still 30s (now via `pruneBudget()`).
- No new Go dependency. Store still does not import GitLab.
- MarkClosed-after-MarkOpen race: benign, see above.
