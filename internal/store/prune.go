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

// PruneStaleOpen deletes open merge requests whose last_seen_at is older
// than cutoff. That bounds growth when close/merge never arrives. Rows
// with a claimed finding are kept: an in-flight DecideAndClaim still
// needs them. A later webhook MarkOpen's and the next prune sees a
// fresh last_seen_at.
func (s *Store) PruneStaleOpen(ctx context.Context, cutoff time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM merge_requests
WHERE closed = 0
  AND last_seen_at < ?
  AND NOT EXISTS (
    SELECT 1 FROM published_findings
    WHERE published_findings.project_path = merge_requests.project_path
      AND published_findings.mr_iid = merge_requests.mr_iid
      AND published_findings.status = 'claimed'
  )
`, cutoff.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: prune stale open: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune stale open rows: %w", err)
	}
	return int(n), nil
}
