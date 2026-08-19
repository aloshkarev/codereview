package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func (s *Store) MarkOpen(ctx context.Context, projectPath string, mrIID int) error {
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: mark open begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureMR(ctx, tx, projectPath, mrIID, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE merge_requests SET closed = 0, closed_at = NULL WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID)
	if err != nil {
		return fmt.Errorf("store: mark open: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: mark open commit: %w", err)
	}
	return nil
}

func (s *Store) Closed(ctx context.Context, projectPath string, mrIID int) (bool, error) {
	var closed int
	err := s.db.QueryRowContext(ctx, `
SELECT closed FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID).Scan(&closed)
	if err == sql.ErrNoRows {
		return false, fmt.Errorf("store: closed: unknown merge request %s!%d", projectPath, mrIID)
	}
	if err != nil {
		return false, fmt.Errorf("store: closed: %w", err)
	}
	return closed != 0, nil
}

func (s *Store) MarkClosed(ctx context.Context, projectPath string, mrIID int) error {
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: mark closed begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureMR(ctx, tx, projectPath, mrIID, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE merge_requests SET closed = 1, closed_at = ? WHERE project_path = ? AND mr_iid = ?
`, now, projectPath, mrIID)
	if err != nil {
		return fmt.Errorf("store: mark closed: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: mark closed commit: %w", err)
	}
	return nil
}

func (s *Store) PruneClosed(ctx context.Context, projectPath string, mrIID int) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: prune closed begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var closed int
	err = tx.QueryRowContext(ctx, `
SELECT closed FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID).Scan(&closed)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("store: prune closed: unknown merge request %s!%d", projectPath, mrIID)
	}
	if err != nil {
		return 0, fmt.Errorf("store: prune closed: %w", err)
	}
	if closed == 0 {
		return 0, fmt.Errorf("store: prune %s!%d: %w", projectPath, mrIID, ErrMROpen)
	}
	res, err := tx.ExecContext(ctx, `
DELETE FROM merge_requests WHERE project_path = ? AND mr_iid = ? AND closed = 1
`, projectPath, mrIID)
	if err != nil {
		return 0, fmt.Errorf("store: prune closed delete: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune closed rows: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: prune closed commit: %w", err)
	}
	return int(n), nil
}

func (s *Store) PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM merge_requests
WHERE closed = 1 AND closed_at IS NOT NULL AND closed_at < ?
`, cutoff.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: prune older than: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune older than rows: %w", err)
	}
	return int(n), nil
}

func (s *Store) PruneExpired(ctx context.Context) (int, error) {
	n := 0
	if s.pruneAge > 0 {
		closed, err := s.PruneOlderThan(ctx, time.Now().Add(-s.pruneAge))
		if err != nil {
			return n, err
		}
		n += closed
	}
	if s.pruneOpenAge > 0 {
		stale, err := s.PruneStaleOpen(ctx, time.Now().Add(-s.pruneOpenAge))
		if err != nil {
			return n, err
		}
		n += stale
	}
	return n, nil
}

// staleOpenPred selects open merge requests that have not been seen since
// cutoff and have no in-flight claimed finding. The merge_requests row is
// kept as a tombstone (findings_pruned=1) so a later Decide returns
// reconcile instead of post.
const staleOpenPred = `
closed = 0
  AND last_seen_at < ?
  AND NOT EXISTS (
    SELECT 1 FROM published_findings
    WHERE published_findings.project_path = merge_requests.project_path
      AND published_findings.mr_iid = merge_requests.mr_iid
      AND published_findings.status = 'claimed'
  )`

// PruneStaleOpen deletes published_findings and runs for open merge
// requests whose last_seen_at is older than cutoff, and marks the cheap
// merge_requests row as a prune tombstone. That bounds finding-row growth
// when close/merge never arrives, while keeping enough memory that a later
// push reconciles via FingerprintMarker instead of posting a duplicate.
// Rows with a claimed finding are kept: an in-flight DecideAndClaim still
// needs them.
func (s *Store) PruneStaleOpen(ctx context.Context, cutoff time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: prune stale open begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cutoffUnix := cutoff.Unix()
	res, err := tx.ExecContext(ctx, `
DELETE FROM published_findings
WHERE (project_path, mr_iid) IN (
  SELECT project_path, mr_iid FROM merge_requests WHERE`+staleOpenPred+`
)`, cutoffUnix)
	if err != nil {
		return 0, fmt.Errorf("store: prune stale open findings: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune stale open findings rows: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM runs
WHERE (project_path, mr_iid) IN (
  SELECT project_path, mr_iid FROM merge_requests WHERE`+staleOpenPred+`
)`, cutoffUnix); err != nil {
		return 0, fmt.Errorf("store: prune stale open runs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE merge_requests SET findings_pruned = 1
WHERE`+staleOpenPred, cutoffUnix); err != nil {
		return 0, fmt.Errorf("store: prune stale open tombstone: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: prune stale open commit: %w", err)
	}
	return int(n), nil
}

func (s *Store) mergeRequestFindingsPruned(ctx context.Context, q querier, project string, iid int) (bool, error) {
	var v int
	err := q.QueryRowContext(ctx, `
SELECT findings_pruned FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, project, iid).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: findings pruned: %w", err)
	}
	return v != 0, nil
}
