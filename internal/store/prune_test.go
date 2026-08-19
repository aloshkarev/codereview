package store

import (
	"errors"
	"strconv"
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
		t.Fatal("closed old MR was not pruned")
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

func TestClosedUnknownMergeRequest(t *testing.T) {
	st := openTemp(t)
	_, err := st.Closed(ctx(), "missing", 1)
	if err == nil {
		t.Fatal("expected error for unknown merge request")
	}
}

func TestPruneStaleOpenDeletesAbandonedOpenMergeRequest(t *testing.T) {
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
	n, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("pruned finding rows = %d, want 1", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("stale open finding rows remain: %d", len(rows))
	}
	if got := tableCount(t, st, "merge_requests"); got != 1 {
		t.Fatalf("merge request tombstone missing: count=%d", got)
	}
	if !mergeRequestFindingsPruned(t, st, "stale/p", 1) {
		t.Fatal("findings_pruned flag unset on the kept merge request row")
	}
	if got := tableCount(t, st, "runs"); got != 0 {
		t.Fatalf("run rows remain after stale-open prune: %d", got)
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
	n, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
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

	closedPruned, err := st.PruneOlderThan(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if closedPruned != closedN {
		t.Fatalf("closed pruned = %d, want %d", closedPruned, closedN)
	}
	stalePruned, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if stalePruned != staleN*findingsEach {
		t.Fatalf("stale finding rows pruned = %d, want %d", stalePruned, staleN*findingsEach)
	}

	assertGrowthBound(t, st, staleN, liveN, findingsEach)

	again, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second stale prune deleted %d finding rows, want 0", again)
	}
	assertGrowthBound(t, st, staleN, liveN, findingsEach)
	t.Logf("growth bound: merge_requests=%d published_findings=%d runs=%d (stale tombstones=%d live=%d findings_each=%d)",
		tableCount(t, st, "merge_requests"), tableCount(t, st, "published_findings"), tableCount(t, st, "runs"),
		staleN, liveN, findingsEach)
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

func assertGrowthBound(t *testing.T, st *Store, staleN, liveN, findingsEach int) {
	t.Helper()
	mrs := tableCount(t, st, "merge_requests")
	if mrs != staleN+liveN {
		t.Fatalf("merge_requests = %d, want %d (stale tombstones + live)", mrs, staleN+liveN)
	}
	findings := tableCount(t, st, "published_findings")
	if findings != liveN*findingsEach {
		t.Fatalf("published_findings = %d, want %d (live MRs only)", findings, liveN*findingsEach)
	}
	if got := tableCount(t, st, "runs"); got != 0 {
		t.Fatalf("runs = %d, want 0", got)
	}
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
