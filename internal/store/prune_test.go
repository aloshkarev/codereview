package store

import (
	"errors"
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
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneStaleOpen(ctx(), time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("pruned = %d, want 1", n)
	}
	rows, err := st.PublishedFor(ctx(), "stale/p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("stale open rows remain: %d", len(rows))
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
