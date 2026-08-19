package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

func TestPruneClosedDeletesHistory(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartRun(ctx(), Run{ProjectPath: "p", MRIID: 1, HeadSHA: "h"}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneClosed(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("pruned MRs = %d, want 1", n)
	}
	all, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatalf("published rows remain after prune: %d", len(all))
	}
	var runs int
	if err := st.db.QueryRowContext(ctx(), `SELECT COUNT(*) FROM runs WHERE project_path = ? AND mr_iid = ?`, "p", 1).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 0 {
		t.Errorf("runs remain = %d", runs)
	}
	if got := tableCount(t, st, "merge_requests"); got != 1 {
		t.Fatalf("merge request tombstone missing: count=%d", got)
	}
	if !mergeRequestFindingsPruned(t, st, "p", 1) {
		t.Fatal("findings_pruned unset after PruneClosed")
	}
}

func TestPruneClosedRefusesOpenMergeRequest(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	_, err := st.PruneClosed(ctx(), "p", 1)
	if err == nil {
		t.Fatal("expected error pruning an open MR")
	}
	if !errors.Is(err, ErrMROpen) {
		t.Errorf("error = %v, want ErrMROpen", err)
	}
	all, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("open MR history was deleted: %d rows", len(all))
	}
}

func TestPruneOlderThanSkipsOpenEvenIfAncient(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "open/proj", 1, "h")); err != nil {
		t.Fatal(err)
	}
	b := finding("r", "b.go", "y", 2, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(b, "closed/proj", 2, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "closed/proj", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1, closed_at = 1 WHERE project_path = ?`, "open/proj"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ?`, "closed/proj"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("pruned = %d, want 1 (closed only)", n)
	}
	openRows, err := st.PublishedFor(ctx(), "open/proj", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(openRows) != 1 {
		t.Fatal("open MR was pruned by age")
	}
	closedRows, err := st.PublishedFor(ctx(), "closed/proj", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(closedRows) != 0 {
		t.Fatal("closed old MR published rows were not pruned")
	}
	if got := tableCount(t, st, "merge_requests"); got != 2 {
		t.Fatalf("closed MR tombstone was deleted: merge_requests=%d", got)
	}
	if !mergeRequestFindingsPruned(t, st, "closed/proj", 2) {
		t.Fatal("closed MR tombstone missing findings_pruned")
	}
}

func TestPruneExpiredUsesConfigMaxAge(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour).Unix()
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = ? WHERE project_path = ?`, old, "p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneExpired(ctx())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("PruneExpired = %d, want 1", n)
	}
}

func TestMarkOpenClearsClosedFlag(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	closed, err := st.Closed(ctx(), "p", 1)
	if err != nil || !closed {
		t.Fatalf("Closed after MarkClosed: closed=%v err=%v", closed, err)
	}
	if err := st.MarkOpen(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	closed, err = st.Closed(ctx(), "p", 1)
	if err != nil || closed {
		t.Fatalf("Closed after MarkOpen: closed=%v err=%v", closed, err)
	}
	_, err = st.PruneClosed(ctx(), "p", 1)
	if !errors.Is(err, ErrMROpen) {
		t.Fatalf("PruneClosed after MarkOpen: %v", err)
	}
}

func TestMarkOpenClearsFindingsPrunedSoSecondLifeTombstones(t *testing.T) {
	st := openTemp(t)
	first := finding("r", "a.go", "first-life", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(first, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	if !mergeRequestFindingsPruned(t, st, "p", 1) {
		t.Fatal("first tombstone must set findings_pruned")
	}
	if got := tombstoneFingerprintCount(t, st, "p", 1); got != 1 {
		t.Fatalf("first-life fingerprints = %d, want 1", got)
	}

	if err := st.MarkOpen(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	if mergeRequestFindingsPruned(t, st, "p", 1) {
		t.Fatal("findings_pruned is an episode flag; MarkOpen must clear it")
	}
	if got := tombstoneFingerprintCount(t, st, "p", 1); got != 1 {
		t.Fatalf("MarkOpen dropped tombstone identities: %d", got)
	}

	second := finding("r2", "b.go", "second-life", 2, model.SeverityMinor)
	if err := st.RecordPublished(ctx(), published(second, "p", 1, "h2")); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ? AND mr_iid = ?`, "p", 1); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("second tombstone = %d, want 1 (reopened then re-abandoned MR)", n)
	}
	rows, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Status == StatusPublished {
			t.Fatalf("stranded second-life published row: %+v", r)
		}
	}
	if got := tombstoneFingerprintCount(t, st, "p", 1); got != 2 {
		t.Fatalf("tombstone fingerprints = %d, want 2 (first-life kept, second-life copied)", got)
	}
	again, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("third prune = %d, want 0", again)
	}
	third := finding("r3", "c.go", "third-life", 3, model.SeverityMajor)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "p",
		MRIID:       1,
		HeadSHA:     "h3",
		Findings:    []model.Finding{first, second, third},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Decision{}
	for _, d := range decs {
		got[d.Finding.Fingerprint] = d
	}
	if d := got[first.Fingerprint]; d.Action != ActionReconcile || !d.RecoverOnly {
		t.Fatalf("first-life after second tombstone = %v recoverOnly=%v, want recover-only", d.Action, d.RecoverOnly)
	}
	if d := got[second.Fingerprint]; d.Action != ActionReconcile || !d.RecoverOnly {
		t.Fatalf("second-life after second tombstone = %v recoverOnly=%v, want recover-only", d.Action, d.RecoverOnly)
	}
	if d := got[third.Fingerprint]; d.Action != ActionPost || d.RecoverOnly {
		t.Fatalf("never-published after second tombstone = %v recoverOnly=%v, want post", d.Action, d.RecoverOnly)
	}
}

func TestClosedUnknownMergeRequest(t *testing.T) {
	st := openTemp(t)
	_, err := st.Closed(ctx(), "missing", 1)
	if err == nil {
		t.Fatal("expected error for unknown merge request")
	}
}

func TestPruneStaleOpenWithoutLookupKeepsFindings(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "stale/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("nil lookup pruned %d, want 0 (fail-safe)", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("fail-safe dropped finding rows: %d", len(rows))
	}
}

func TestPruneStaleOpenLookup404KeepsFindings(t *testing.T) {
	st := openTemp(t)
	logBuf := captureStoreLog(t, st)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "stale/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), func(context.Context, string, int) (MRState, error) {
		return "", fmt.Errorf("gitlab 404 not found")
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("404 lookup marked closed %d, want 0 (fail-safe)", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("404 lookup dropped finding rows: %d", len(rows))
	}
	closed, err := st.Closed(ctx(), "stale/p", 1)
	if err != nil || closed {
		t.Fatalf("404 must not start the closed max_age clock: closed=%v err=%v", closed, err)
	}
	got := logBuf.String()
	if !strings.Contains(got, "404") || !strings.Contains(got, "keeping published rows") {
		t.Fatalf("404 lookup skip must be logged: %q", got)
	}
}

func TestPruneStaleOpenStopsWhenContextDone(t *testing.T) {
	st := openTemp(t)
	for i := 1; i <= 5; i++ {
		a := finding("r", "a.go", fmt.Sprintf("x%d", i), i, model.SeverityInfo)
		if err := st.RecordPublished(ctx(), published(a, "stale/p", i, "h")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx())
	defer cancel()
	calls := 0
	n, err := st.PruneStaleOpenVerified(ctx, time.Unix(100, 0), func(context.Context, string, int) (MRState, error) {
		calls++
		if calls == 1 {
			cancel()
		}
		return "", fmt.Errorf("slow gitlab")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v n=%d calls=%d, want context.Canceled", err, n, calls)
	}
	if calls != 1 {
		t.Fatalf("lookup calls=%d, want 1 (stop when ctx is done)", calls)
	}
	if n != 0 {
		t.Fatalf("marked closed=%d, want 0", n)
	}
}

func TestPruneStaleOpenLookupErrorKeepsFindings(t *testing.T) {
	st := openTemp(t)
	logBuf := captureStoreLog(t, st)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "stale/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	const leaked = "glpat-THIS-MUST-NOT-APPEAR-IN-LOGS"
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), func(context.Context, string, int) (MRState, error) {
		return "", fmt.Errorf("gitlab 401 unauthorized token=%s", leaked)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("error lookup pruned %d, want 0 (fail-safe)", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("unauthenticated GitLab dropped finding rows: %d", len(rows))
	}
	got := logBuf.String()
	if !strings.Contains(got, "stale/p") || !strings.Contains(got, "mr_iid") || !strings.Contains(got, "401") {
		t.Fatalf("lookup skip must be visible to an operator: log=%q", got)
	}
	if !strings.Contains(got, "keeping published rows") {
		t.Fatalf("log must say rows are kept: %q", got)
	}
	if strings.Contains(got, leaked) || strings.Contains(got, "glpat-THIS") {
		t.Fatalf("token leaked in prune log: %q", got)
	}
}

func TestPruneStaleOpenAllLookupErrorsWarnsRowsDoNotConverge(t *testing.T) {
	st := openTemp(t)
	logBuf := captureStoreLog(t, st)
	for i := 1; i <= 3; i++ {
		a := finding("r", "a.go", fmt.Sprintf("x%d", i), i, model.SeverityInfo)
		if err := st.RecordPublished(ctx(), published(a, "stale/p", i, "h")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), func(context.Context, string, int) (MRState, error) {
		return "", fmt.Errorf("gitlab 401 token revoked")
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("marked closed = %d, want 0", n)
	}
	got := logBuf.String()
	if !strings.Contains(got, "not converging") {
		t.Fatalf("all-error tick must Warn that stale-open rows are not converging: %q", got)
	}
	if strings.Contains(got, "glpat-") {
		t.Fatalf("token prefix in log: %q", got)
	}
}

func TestPruneStaleOpenVerifiedMarksClosedWhenGitLabSaysClosed(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "stale/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartRun(ctx(), Run{ProjectPath: "stale/p", MRIID: 1, HeadSHA: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), closedLookup)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("marked closed = %d, want 1", n)
	}
	closed, err := st.Closed(ctx(), "stale/p", 1)
	if err != nil || !closed {
		t.Fatalf("Closed after verify: closed=%v err=%v", closed, err)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("MarkClosed must not drop findings before max_age: %d", len(rows))
	}
}

func TestPruneStaleOpenVerifiedKeepsStillOpen(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "stale/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmDismissed(ctx(), "stale/p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), openedLookup)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("still-open marked closed = %d, want 0", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != StatusDismissed {
		t.Fatalf("still-open dismissed row lost: %+v", rows)
	}
}

func TestPruneOlderThanKeepsDismissedAndResolved(t *testing.T) {
	st := openTemp(t)
	pub := finding("r", "a.go", "x", 1, model.SeverityInfo)
	dis := finding("r", "b.go", "y", 2, model.SeverityInfo)
	res := finding("r", "c.go", "z", 3, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(pub, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(dis, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmDismissed(ctx(), "p", 1, dis.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(res, "p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmResolved(ctx(), "p", 1, res.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ?`, "p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("tombstoned = %d, want 1", n)
	}
	rows, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	got := map[Status]int{}
	for _, r := range rows {
		got[r.Status]++
	}
	if got[StatusDismissed] != 1 || got[StatusResolved] != 1 || got[StatusPublished] != 0 {
		t.Fatalf("after tombstone statuses = %v, want dismissed+resolved kept, published dropped", got)
	}
	if !mergeRequestFindingsPruned(t, st, "p", 1) {
		t.Fatal("findings_pruned unset")
	}
	again, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second tombstone = %d, want 0", again)
	}
}

func TestPruneClosedDoesNotRecordEmptyLegacyFingerprintList(t *testing.T) {
	st := openTemp(t)
	st.SetLogger(slog.New(slog.DiscardHandler))
	if err := st.MarkClosed(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `
UPDATE merge_requests SET findings_pruned = 1, pruned_fingerprints_recorded = 0, closed_at = 1
WHERE project_path = ? AND mr_iid = ?
`, "p", 1); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneClosed(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("PruneClosed = %d, want 1", n)
	}
	if mergeRequestPrunedFingerprintsRecorded(t, st, "p", 1) {
		t.Fatal("PruneClosed must not set pruned_fingerprints_recorded on an empty legacy tombstone")
	}
	fresh := finding("r", "a.go", "never-published", 1, model.SeverityInfo)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h", Findings: []model.Finding{fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionReconcile || !decs[0].RecoverOnly {
		t.Fatalf("after empty PruneClosed = %v recoverOnly=%v, want recover-only (legacy list still unknown)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
}

func TestPruneExpiredTombstonesClosedAgedWhenStaleOpenCanceled(t *testing.T) {
	st := openTemp(t)
	closed := finding("r", "a.go", "closed-aged", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(closed, "closed/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(ctx(), "closed/p", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ?`, "closed/p"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		a := finding("r", "a.go", fmt.Sprintf("stale-%d", i), i, model.SeverityInfo)
		if err := st.RecordPublished(ctx(), published(a, "stale/p", i, "h")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	pctx, cancel := context.WithCancel(ctx())
	defer cancel()
	calls := 0
	n, err := st.PruneExpiredVerified(pctx, func(context.Context, string, int) (MRState, error) {
		calls++
		if calls == 1 {
			cancel()
		}
		return "", fmt.Errorf("slow gitlab")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v n=%d calls=%d, want context.Canceled", err, n, calls)
	}
	if n < 1 {
		t.Fatalf("tombstoned = %d, want at least the closed-aged MR before the stale-open cancel", n)
	}
	rows, err := st.PublishedFor(ctx(), "closed/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("closed-aged published rows survived a cancelled stale-open pass: %d", len(rows))
	}
}

func TestPruneStaleOpenKeepsRecentOpenAndClaimed(t *testing.T) {
	st := openTemp(t)
	recent := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(recent, "recent/p", 1, "h")); err != nil {
		t.Fatal(err)
	}
	claimed := finding("r", "b.go", "y", 2, model.SeverityInfo)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "claimed/p",
		MRIID:       2,
		HeadSHA:     "h",
		Findings:    []model.Finding{claimed},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "claimed/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), closedLookup)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("pruned = %d, want 0 (recent last_seen and claimed rows)", n)
	}
	recentRows, err := st.PublishedFor(ctx(), "recent/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(recentRows) != 1 {
		t.Fatal("recent open MR was pruned")
	}
	claimedRows, err := st.PublishedFor(ctx(), "claimed/p", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimedRows) != 1 || claimedRows[0].Status != StatusClaimed {
		t.Fatalf("claimed in-flight row was pruned: %+v", claimedRows)
	}
}

func TestPruneStaleOpenBoundsGrowthAcrossManyMergeRequests(t *testing.T) {
	st := openTemp(t)
	const staleN, liveN, closedN, findingsEach = 40, 5, 8, 4
	for i := 0; i < staleN; i++ {
		seedMRFindings(t, st, "stale", i+1, findingsEach)
	}
	for i := 0; i < liveN; i++ {
		seedMRFindings(t, st, "live", i+1, findingsEach)
	}
	for i := 0; i < closedN; i++ {
		seedMRFindings(t, st, "closed", i+1, findingsEach)
		if err := st.MarkClosed(ctx(), "closed", i+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ?`, "closed"); err != nil {
		t.Fatal(err)
	}

	if got := tableCount(t, st, "published_findings"); got != (staleN+liveN+closedN)*findingsEach {
		t.Fatalf("pre-prune findings = %d", got)
	}

	marked, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), func(_ context.Context, project string, _ int) (MRState, error) {
		if project == "stale" {
			return MRStateClosed, nil
		}
		return MRStateOpened, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if marked != staleN {
		t.Fatalf("stale marked closed = %d, want %d", marked, staleN)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ?`, "stale"); err != nil {
		t.Fatal(err)
	}

	closedPruned, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if closedPruned != closedN+staleN {
		t.Fatalf("closed+stale tombstoned = %d, want %d", closedPruned, closedN+staleN)
	}

	assertGrowthBound(t, st, staleN, liveN, closedN, findingsEach)

	again, err := st.PruneStaleOpenVerified(ctx(), time.Unix(100, 0), func(_ context.Context, project string, _ int) (MRState, error) {
		if project == "stale" {
			return MRStateClosed, nil
		}
		return MRStateOpened, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second stale verify marked %d, want 0", again)
	}
	againClosed, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if againClosed != 0 {
		t.Fatalf("second age prune tombstoned %d, want 0", againClosed)
	}
	assertGrowthBound(t, st, staleN, liveN, closedN, findingsEach)
	t.Logf("growth bound: merge_requests=%d published_findings=%d tombstone_fingerprints=%d runs=%d (stale tombstones=%d live=%d closed tombstones=%d findings_each=%d; dismissed/resolved/claimed on tombstones would remain if present)",
		tableCount(t, st, "merge_requests"), tableCount(t, st, "published_findings"), tableCount(t, st, "tombstone_fingerprints"), tableCount(t, st, "runs"),
		staleN, liveN, closedN, findingsEach)
}

func seedMRFindings(t *testing.T, st *Store, project string, iid, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		f := finding("r", "a.go", project+"-"+strconv.Itoa(iid)+"-"+strconv.Itoa(i), i+1, model.SeverityInfo)
		if err := st.RecordPublished(ctx(), published(f, project, iid, "h")); err != nil {
			t.Fatal(err)
		}
	}
}

func assertGrowthBound(t *testing.T, st *Store, staleN, liveN, closedN, findingsEach int) {
	t.Helper()
	mrs := tableCount(t, st, "merge_requests")
	if mrs != staleN+liveN+closedN {
		t.Fatalf("merge_requests = %d, want %d (stale tombstones + live + closed tombstones)", mrs, staleN+liveN+closedN)
	}
	findings := tableCount(t, st, "published_findings")
	if findings != liveN*findingsEach {
		t.Fatalf("published_findings = %d, want %d (live published rows; this fixture has no dismissed/resolved/claimed leftovers)", findings, liveN*findingsEach)
	}
	wantFPs := (staleN + closedN) * findingsEach
	if got := tableCount(t, st, "tombstone_fingerprints"); got != wantFPs {
		t.Fatalf("tombstone_fingerprints = %d, want %d (published identities kept after tombstone)", got, wantFPs)
	}
	if got := tableCount(t, st, "runs"); got != 0 {
		t.Fatalf("runs = %d, want 0", got)
	}
}

func closedLookup(context.Context, string, int) (MRState, error) {
	return MRStateClosed, nil
}

func openedLookup(context.Context, string, int) (MRState, error) {
	return MRStateOpened, nil
}

func tableCount(t *testing.T, st *Store, table string) int {
	t.Helper()
	var n int
	q := "SELECT COUNT(*) FROM " + table
	if err := st.db.QueryRowContext(ctx(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mergeRequestFindingsPruned(t *testing.T, st *Store, project string, iid int) bool {
	t.Helper()
	var v int
	err := st.db.QueryRowContext(ctx(), `
SELECT findings_pruned FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, project, iid).Scan(&v)
	if err != nil {
		t.Fatal(err)
	}
	return v != 0
}

func mergeRequestPrunedFingerprintsRecorded(t *testing.T, st *Store, project string, iid int) bool {
	t.Helper()
	var v int
	err := st.db.QueryRowContext(ctx(), `
SELECT pruned_fingerprints_recorded FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, project, iid).Scan(&v)
	if err != nil {
		t.Fatal(err)
	}
	return v != 0
}

func tombstoneFingerprintCount(t *testing.T, st *Store, project string, iid int) int {
	t.Helper()
	var n int
	err := st.db.QueryRowContext(ctx(), `
SELECT COUNT(*) FROM tombstone_fingerprints WHERE project_path = ? AND mr_iid = ?
`, project, iid).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func captureStoreLog(t *testing.T, st *Store) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	st.SetLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &buf
}
