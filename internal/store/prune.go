package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// MRState is GitLab's merge-request state string. The store does not call
// GitLab; PruneStaleOpenVerified's caller supplies a lookup.
type MRState string

const (
	MRStateOpened MRState = "opened"
	MRStateClosed MRState = "closed"
	MRStateMerged MRState = "merged"
)

// MRStateLookup reports GitLab's state for one merge request.
// Return an error to fail-safe: the store keeps finding rows rather than
// pruning state it could not verify. One call per stale-open merge request
// per prune tick.
type MRStateLookup func(ctx context.Context, project string, iid int) (MRState, error)

type staleOpenMR struct {
	ProjectPath string
	MRIID       int
}

// MarkOpen records that the merge request is open again. It clears closed
// and findings_pruned so a later closed-and-aged prune can tombstone
// second-life published rows. tombstone_fingerprints and
// pruned_fingerprints_recorded stay: first-life identities remain
// RecoverOnly. A pre-v3 tombstone with no list logs a Warn; RecoverOnly-all
// ends because findings_pruned is cleared.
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
	var pruned, recorded int
	err = tx.QueryRowContext(ctx, `
SELECT findings_pruned, pruned_fingerprints_recorded FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID).Scan(&pruned, &recorded)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("store: mark open tombstone state: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
UPDATE merge_requests SET closed = 0, closed_at = NULL, findings_pruned = 0 WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID)
	if err != nil {
		return fmt.Errorf("store: mark open: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: mark open commit: %w", err)
	}
	if pruned != 0 && recorded == 0 {
		s.logger().Warn("reopened merge request has a pre-v3 tombstone with no fingerprint list; new findings will post, and previously published findings may be posted again",
			"project", projectPath, "mr_iid", mrIID)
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
	n, err := tombstoneMergeRequest(ctx, tx, `
project_path = ? AND mr_iid = ? AND closed = 1
`, projectPath, mrIID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: prune closed commit: %w", err)
	}
	return n, nil
}

const closedAgedPred = `
closed = 1 AND closed_at IS NOT NULL AND closed_at < ? AND findings_pruned = 0`

func (s *Store) PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: prune older than begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := tombstoneMergeRequest(ctx, tx, closedAgedPred, cutoff.Unix())
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: prune older than commit: %w", err)
	}
	return n, nil
}

// tombstoneMergeRequest drops published rows (the bulk of closed-MR growth)
// and runs, and sets findings_pruned=1, but keeps the merge_requests row
// forever. findings_pruned is an episode flag: MarkOpen clears it so a
// reopened merge request can be tombstoned again. tombstone_fingerprints
// and pruned_fingerprints_recorded stay. Before deleting published rows it
// records their fingerprints so a later DecideAndClaim can tell a tombstone
// identity (RecoverOnly, miss must not post) from a never-published finding
// (ActionPost) and from a crash claim. A pre-v3 tombstone with no list
// keeps pruned_fingerprints_recorded=0 unless this copy produced at least
// one fingerprint. Dismissed, resolved, and claimed rows stay and never
// expire: those statuses cannot be recovered from GitLab after a human
// deleted or closed a thread, and there is no store-visible state in which
// they are genuinely dead. pred is a WHERE fragment on merge_requests; args
// bind to that fragment and are reused for the child-table deletes.
func tombstoneMergeRequest(ctx context.Context, tx *sql.Tx, pred string, args ...any) (int, error) {
	in := `(project_path, mr_iid) IN (SELECT project_path, mr_iid FROM merge_requests WHERE ` + pred + `)`
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO tombstone_fingerprints (project_path, mr_iid, fingerprint)
SELECT project_path, mr_iid, fingerprint FROM published_findings
WHERE status = 'published' AND `+in, args...); err != nil {
		return 0, fmt.Errorf("store: tombstone fingerprints: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM published_findings
WHERE status = 'published' AND `+in, args...); err != nil {
		return 0, fmt.Errorf("store: tombstone published findings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM runs WHERE `+in, args...); err != nil {
		return 0, fmt.Errorf("store: tombstone runs: %w", err)
	}
	res, err := tx.ExecContext(ctx, `
UPDATE merge_requests SET findings_pruned = 1,
	pruned_fingerprints_recorded = CASE
		WHEN pruned_fingerprints_recorded = 1 THEN 1
		WHEN findings_pruned = 0 THEN 1
		WHEN EXISTS (
			SELECT 1 FROM tombstone_fingerprints t
			WHERE t.project_path = merge_requests.project_path
			  AND t.mr_iid = merge_requests.mr_iid
		) THEN 1
		ELSE 0
	END
WHERE `+pred, args...)
	if err != nil {
		return 0, fmt.Errorf("store: tombstone merge request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: tombstone merge request rows: %w", err)
	}
	return int(n), nil
}

func (s *Store) PruneExpired(ctx context.Context) (int, error) {
	return s.PruneExpiredVerified(ctx, nil)
}

// PruneExpiredVerified is PruneExpired with a GitLab state lookup. A nil
// lookup fails safe: stale-open finding rows are kept. Closed-and-aged
// merge requests are still tombstoned.
func (s *Store) PruneExpiredVerified(ctx context.Context, lookup MRStateLookup) (int, error) {
	n := 0
	if s.pruneAge > 0 {
		closed, err := s.PruneOlderThan(ctx, time.Now().Add(-s.pruneAge))
		if err != nil {
			return n, err
		}
		n += closed
	}
	if s.pruneOpenAge > 0 {
		stale, err := s.PruneStaleOpenVerified(ctx, time.Now().Add(-s.pruneOpenAge), lookup)
		if err != nil {
			return n, err
		}
		n += stale
	}
	return n, nil
}

// staleOpenPred selects open merge requests that have not been seen since
// cutoff and have no in-flight claimed finding.
const staleOpenPred = `
closed = 0
  AND last_seen_at < ?
  AND NOT EXISTS (
    SELECT 1 FROM published_findings
    WHERE published_findings.project_path = merge_requests.project_path
      AND published_findings.mr_iid = merge_requests.mr_iid
      AND published_findings.status = 'claimed'
  )`

// PruneStaleOpen fails safe: without a GitLab lookup it does not delete
// finding rows of merge requests that still look open. Use
// PruneStaleOpenVerified when a lookup is available.
func (s *Store) PruneStaleOpen(ctx context.Context, cutoff time.Time) (int, error) {
	return s.PruneStaleOpenVerified(ctx, cutoff, nil)
}

// PruneStaleOpenVerified asks lookup whether each stale-open merge request
// is still open. Genuinely closed or merged MRs are MarkClosed so the
// closed-plus-aged path can tombstone them. Still-open MRs keep every
// finding row (live state, bounded by the team). A nil lookup, or a lookup
// error, keeps the rows.
func (s *Store) PruneStaleOpenVerified(ctx context.Context, cutoff time.Time, lookup MRStateLookup) (int, error) {
	if lookup == nil {
		return 0, nil
	}
	stale, err := s.listStaleOpen(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	n := 0
	skipped := 0
	for _, mr := range stale {
		if err := ctx.Err(); err != nil {
			return n, fmt.Errorf("store: prune stale open: %w", err)
		}
		state, err := lookup(ctx, mr.ProjectPath, mr.MRIID)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return n, fmt.Errorf("store: prune stale open: %w", ctxErr)
			}
			s.logger().Warn("prune stale-open lookup failed; keeping published rows",
				"project", mr.ProjectPath, "mr_iid", mr.MRIID, "err", redactErrForLog(err))
			skipped++
			continue
		}
		switch state {
		case MRStateClosed, MRStateMerged:
			if err := s.MarkClosed(ctx, mr.ProjectPath, mr.MRIID); err != nil {
				return n, err
			}
			n++
		}
	}
	if skipped > 0 && skipped == len(stale) && n == 0 {
		s.logger().Warn("prune stale-open: every lookup failed; stale-open published rows are not converging; they stay until GitLab returns 200 closed/merged or a close webhook arrives — crev cannot bound that growth without pruning unverified state",
			"skipped", skipped)
	} else if skipped > 0 {
		s.logger().Warn("prune stale-open skipped lookups; kept published rows",
			"skipped", skipped, "marked_closed", n, "stale", len(stale))
	}
	return n, nil
}

func (s *Store) listStaleOpen(ctx context.Context, cutoff time.Time) ([]staleOpenMR, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT project_path, mr_iid FROM merge_requests WHERE`+staleOpenPred, cutoff.Unix())
	if err != nil {
		return nil, fmt.Errorf("store: list stale open: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []staleOpenMR
	for rows.Next() {
		var mr staleOpenMR
		if err := rows.Scan(&mr.ProjectPath, &mr.MRIID); err != nil {
			return nil, fmt.Errorf("store: list stale open scan: %w", err)
		}
		out = append(out, mr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list stale open rows: %w", err)
	}
	return out, nil
}

type tombstoneState struct {
	pruned   bool
	fpsKnown bool
	fps      map[string]struct{}
}

func (t tombstoneState) recoverOnly(fp string) bool {
	if t.fpsKnown {
		_, ok := t.fps[fp]
		return ok
	}
	return t.pruned
}

func (t tombstoneState) legacyAll() bool {
	return t.pruned && !t.fpsKnown
}

func (s *Store) loadTombstoneState(ctx context.Context, q querier, project string, iid int) (tombstoneState, error) {
	var pruned, recorded int
	err := q.QueryRowContext(ctx, `
SELECT findings_pruned, pruned_fingerprints_recorded FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, project, iid).Scan(&pruned, &recorded)
	if err == sql.ErrNoRows {
		return tombstoneState{}, nil
	}
	if err != nil {
		return tombstoneState{}, fmt.Errorf("store: tombstone state: %w", err)
	}
	ts := tombstoneState{pruned: pruned != 0, fpsKnown: recorded != 0, fps: map[string]struct{}{}}
	if !ts.pruned && !ts.fpsKnown {
		return ts, nil
	}
	rows, err := q.QueryContext(ctx, `
SELECT fingerprint FROM tombstone_fingerprints WHERE project_path = ? AND mr_iid = ?
`, project, iid)
	if err != nil {
		return tombstoneState{}, fmt.Errorf("store: tombstone fingerprints: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			return tombstoneState{}, fmt.Errorf("store: tombstone fingerprints scan: %w", err)
		}
		ts.fps[fp] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return tombstoneState{}, fmt.Errorf("store: tombstone fingerprints rows: %w", err)
	}
	return ts, nil
}

func redactErrForLog(err error) string {
	if err == nil {
		return ""
	}
	return redactSecretsForLog(err.Error())
}

func redactSecretsForLog(s string) string {
	for _, prefix := range []string{"glpat-", "gloas-", "gldt-", "glptt-"} {
		start := 0
		for {
			rel := strings.Index(s[start:], prefix)
			if rel < 0 {
				break
			}
			i := start + rel
			j := i + len(prefix)
			for j < len(s) {
				c := s[j]
				if c == ' ' || c == '"' || c == '\'' || c == ',' || c == ';' || c == '\n' || c == '\t' {
					break
				}
				j++
			}
			s = s[:i] + prefix + "[redacted]" + s[j:]
			start = i + len(prefix) + len("[redacted]")
		}
	}
	return s
}
