// Package store persists published-finding fingerprints and run audit rows so
// GitLab publishing is idempotent across pipeline retries.
//
// This package does not talk to GitLab. T19 calls the store, then GitLab, then
// the store again. The ordering is mandatory:
//
//  1. DecideAndClaim — reserve the write lock and claim every post before any
//     GitLab HTTP. Production publishing must not call Decide: two pipelines
//     that both Decide then post will duplicate comments, and the store cannot
//     stop that. Decide is dry-run only.
//  2. GitLab create / update / resolve, or a marker search, exactly as the
//     Action godoc requires. Every created discussion body must contain
//     FingerprintMarker(fingerprint).
//  3. RecordPublished or ConfirmResolved / ConfirmDismissed after GitLab
//     succeeds. Never record success without the GitLab ids.
//
// ActionReconcile recovers GitLab ids after a crash (claimed row, empty
// ids) or after a closed-MR tombstone dropped published rows. T19 searches
// discussions for FingerprintMarker before posting or resolving. A tombstone
// miss must not post: the thread may have been deleted by a human. That
// distinction lives in tombstone_fingerprints (and, for pre-v3 databases,
// findings_pruned without a recorded list, until the merge request is
// reopened or one DecideAndClaim records the fingerprints it saw).
// findings_pruned itself is an episode flag: MarkOpen clears it so a
// later closed-and-aged prune can tombstone second-life published rows.
// It survives claim, crash,
// restart, and a second DecideAndClaim. Omitting the marker, ignoring
// reconcile, calling Decide on a live run, or recording empty ids silently
// loses the no-duplicate guarantee.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"

	_ "modernc.org/sqlite"
)

var (
	ErrNewerSchema      = errors.New("database schema is newer than this binary")
	ErrDisabled         = errors.New("store is disabled")
	ErrMROpen           = errors.New("merge request is open")
	ErrEmptyFingerprint = errors.New("empty fingerprint")
	ErrEmptyGitLabIDs   = errors.New("empty GitLab discussion or note id")
)

type Store struct {
	log          *slog.Logger
	db           *sql.DB
	path         string
	pruneAge     time.Duration
	pruneOpenAge time.Duration
}

type Run struct {
	ID          int64
	ProjectPath string
	MRIID       int
	HeadSHA     string
	StartedAt   time.Time
	FinishedAt  time.Time
	ToolVersion string
	Findings    int
	Degraded    bool
	Incomplete  bool
}

type RunOutcome struct {
	Findings        int
	Degraded        bool
	Incomplete      bool
	PassesPlanned   int
	PassesCompleted int
}

type Status string

const (
	StatusClaimed   Status = "claimed"
	StatusPublished Status = "published"
	StatusResolved  Status = "resolved"
	StatusDismissed Status = "dismissed"
)

// PublishedFinding is the persisted identity of one fingerprint on one MR.
// It holds GitLab ids and line/path/severity metadata, never review text.
type PublishedFinding struct {
	Fingerprint  string
	ProjectPath  string
	MRIID        int
	DiscussionID string
	NoteID       int
	Path         string
	Line         int
	Severity     model.Severity
	PublishedAt  time.Time
	HeadSHA      string
	Status       Status
	ClaimedAt    time.Time
}

func Open(path string) (*Store, error) {
	return OpenConfig(config.Store{Path: path})
}

func OpenConfig(cfg config.Store) (*Store, error) {
	if !cfg.EnabledStore() {
		return nil, ErrDisabled
	}
	path := cfg.Path
	if path == "" {
		return nil, fmt.Errorf("store.path: must not be empty")
	}
	memory := isMemoryPath(path)
	if !memory {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("store: create directory for %s: %w", path, err)
			}
		}
	}
	busy := cfg.BusyWait()
	dsn := fileDSN(path, busy)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, pruneAge: cfg.PruneAge(), pruneOpenAge: cfg.PruneOpenAge(), log: slog.Default()}
	if err := s.Ping(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.Migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func isMemoryPath(path string) bool {
	return path == ":memory:" || strings.Contains(path, "mode=memory")
}

func fileDSN(path string, busy time.Duration) string {
	ms := busy.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", ms))
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	if isMemoryPath(path) {
		name := fmt.Sprintf("crev-mem-%d", time.Now().UnixNano())
		return "file:" + name + "?mode=memory&" + q.Encode()
	}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	abs := path
	if !filepath.IsAbs(path) {
		if a, err := filepath.Abs(path); err == nil {
			abs = a
		}
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: q.Encode()}
	return u.String()
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("store: close %s: %w", s.path, err)
	}
	return nil
}

// SetLogger directs store Warn lines (legacy tombstones, skipped GitLab
// lookups) to log. Nil uses slog.Default.
func (s *Store) SetLogger(log *slog.Logger) {
	if s == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	s.log = log
}

func (s *Store) logger() *slog.Logger {
	if s != nil && s.log != nil {
		return s.log
	}
	return slog.Default()
}

func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("store: ping %s: %w", s.path, err)
	}
	return nil
}

// Migrate applies pending schema versions inside one BEGIN IMMEDIATE
// transaction. A crash mid-migration rolls the whole batch back: the version
// bump and the CREATE statements commit together, so a current version cannot
// be stored without its tables. Re-Migrate at the current version is a no-op
// besides verifying those tables still exist.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: migrate %s begin: %w", s.path, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("store: migrate %s: %w", s.path, err)
	}
	got, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return fmt.Errorf("store: migrate %s: %w", s.path, err)
	}
	if got > currentSchemaVersion {
		return fmt.Errorf("store: %s schema version %d is newer than %d: %w", s.path, got, currentSchemaVersion, ErrNewerSchema)
	}
	for v := got; v < currentSchemaVersion; v++ {
		for i, stmt := range migrations[v] {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("store: migrate %s to v%d statement %d: %w", s.path, v+1, i, err)
			}
		}
		if err := writeSchemaVersion(ctx, tx, v+1); err != nil {
			return fmt.Errorf("store: migrate %s: %w", s.path, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: migrate %s commit: %w", s.path, err)
	}
	if err := s.verifyRequiredTables(ctx); err != nil {
		return err
	}
	return nil
}

// requiredTables must exist once schema_version matches this binary. Synthetic
// wreckage (version current, table dropped) is refused at Open; a real crash
// mid-Migrate cannot produce that state because the transaction is atomic.
var requiredTables = []string{"schema_version", "merge_requests", "published_findings", "runs", "tombstone_fingerprints"}

func (s *Store) verifyRequiredTables(ctx context.Context) error {
	for _, table := range requiredTables {
		var name string
		err := s.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: %s missing table %s at schema version %d", s.path, table, currentSchemaVersion)
		}
		if err != nil {
			return fmt.Errorf("store: %s verify table %s: %w", s.path, table, err)
		}
	}
	return nil
}

func readSchemaVersion(ctx context.Context, tx *sql.Tx) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT version FROM schema_version LIMIT 1`).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

func writeSchemaVersion(ctx context.Context, tx *sql.Tx, v int) error {
	res, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, v)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (?)`, v)
		return err
	}
	return nil
}

func (s *Store) ensureMR(ctx context.Context, exec execer, project string, iid int, now int64) error {
	_, err := exec.ExecContext(ctx, `
INSERT INTO merge_requests (project_path, mr_iid, last_seen_at)
VALUES (?, ?, ?)
ON CONFLICT (project_path, mr_iid) DO UPDATE SET last_seen_at = excluded.last_seen_at
`, project, iid, now)
	if err != nil {
		return fmt.Errorf("store: upsert merge request %s!%d: %w", project, iid, err)
	}
	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// RecordPublished confirms a GitLab create or update after it succeeded.
// Call this only after GitLab returned ids: DiscussionID must be non-empty
// and NoteID must be non-zero. Recording without ids would mark the row
// published and make the next DecideAndClaim skip forever, silencing a
// finding that was never posted.
func (s *Store) RecordPublished(ctx context.Context, f PublishedFinding) error {
	if f.Fingerprint == "" {
		return fmt.Errorf("store: record published: %w", ErrEmptyFingerprint)
	}
	if f.DiscussionID == "" || f.NoteID == 0 {
		return fmt.Errorf("store: record published: %w", ErrEmptyGitLabIDs)
	}
	now := time.Now().Unix()
	publishedAt := f.PublishedAt.Unix()
	if f.PublishedAt.IsZero() {
		publishedAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: record published begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureMR(ctx, tx, f.ProjectPath, f.MRIID, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO published_findings (
	project_path, mr_iid, fingerprint, discussion_id, note_id, path, line, severity,
	published_at, head_sha, status, claimed_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (project_path, mr_iid, fingerprint) DO UPDATE SET
	discussion_id = excluded.discussion_id,
	note_id = excluded.note_id,
	path = excluded.path,
	line = excluded.line,
	severity = excluded.severity,
	published_at = excluded.published_at,
	head_sha = excluded.head_sha,
	status = excluded.status
`, f.ProjectPath, f.MRIID, f.Fingerprint, f.DiscussionID, f.NoteID, f.Path, f.Line, string(f.Severity),
		publishedAt, f.HeadSHA, string(StatusPublished), now)
	if err != nil {
		return fmt.Errorf("store: record published %s: %w", f.Fingerprint, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: record published commit: %w", err)
	}
	return nil
}

func (s *Store) AlreadyPublished(ctx context.Context, projectPath string, mrIID int, fingerprint string) (PublishedFinding, bool, error) {
	p, err := s.scanOnePublished(ctx, s.db, `
SELECT `+publishedCols+` FROM published_findings
WHERE project_path = ? AND mr_iid = ? AND fingerprint = ?
`, projectPath, mrIID, fingerprint)
	if err == sql.ErrNoRows {
		return PublishedFinding{}, false, nil
	}
	if err != nil {
		return PublishedFinding{}, false, fmt.Errorf("store: already published: %w", err)
	}
	return p, true, nil
}

func (s *Store) PublishedFor(ctx context.Context, projectPath string, mrIID int) ([]PublishedFinding, error) {
	rows, err := s.queryPublished(ctx, s.db, `
SELECT `+publishedCols+` FROM published_findings
WHERE project_path = ? AND mr_iid = ?
ORDER BY fingerprint
`, projectPath, mrIID)
	if err != nil {
		return nil, fmt.Errorf("store: published for: %w", err)
	}
	return rows, nil
}

// CountLegacyTombstones returns how many merge requests still apply
// RecoverOnly to every missing fingerprint because they were tombstoned
// before schema v3 recorded a fingerprint list.
func (s *Store) CountLegacyTombstones(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM merge_requests WHERE findings_pruned = 1 AND pruned_fingerprints_recorded = 0
`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count legacy tombstones: %w", err)
	}
	return n, nil
}

// CountStaleOpen returns how many open merge requests have not been seen
// since cutoff. Doctor uses this to show rows that prune will not drop
// unless GitLab returns 200 closed/merged.
func (s *Store) CountStaleOpen(ctx context.Context, cutoff time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM merge_requests WHERE closed = 0 AND last_seen_at < ?
`, cutoff.Unix()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count stale open: %w", err)
	}
	return n, nil
}

func (s *Store) SummaryNoteID(ctx context.Context, projectPath string, mrIID int) (int, bool, error) {
	var id sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT summary_note_id FROM merge_requests WHERE project_path = ? AND mr_iid = ?
`, projectPath, mrIID).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: summary note id: %w", err)
	}
	if !id.Valid {
		return 0, false, nil
	}
	return int(id.Int64), true, nil
}

func (s *Store) SetSummaryNoteID(ctx context.Context, projectPath string, mrIID int, noteID int) error {
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set summary note begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureMR(ctx, tx, projectPath, mrIID, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE merge_requests SET summary_note_id = ? WHERE project_path = ? AND mr_iid = ?
`, noteID, projectPath, mrIID)
	if err != nil {
		return fmt.Errorf("store: set summary note: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: set summary note commit: %w", err)
	}
	return nil
}

func (s *Store) StartRun(ctx context.Context, r Run) (int64, error) {
	now := r.StartedAt.Unix()
	if r.StartedAt.IsZero() {
		now = time.Now().Unix()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: start run begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureMR(ctx, tx, r.ProjectPath, r.MRIID, now); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO runs (project_path, mr_iid, head_sha, started_at, tool_version)
VALUES (?, ?, ?, ?, ?)
`, r.ProjectPath, r.MRIID, r.HeadSHA, now, r.ToolVersion)
	if err != nil {
		return 0, fmt.Errorf("store: start run: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: start run id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: start run commit: %w", err)
	}
	return id, nil
}

func (s *Store) FinishRun(ctx context.Context, id int64, findings int) error {
	return s.FinishRunOutcome(ctx, id, RunOutcome{Findings: findings})
}

func (s *Store) FinishRunOutcome(ctx context.Context, id int64, o RunOutcome) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE runs SET finished_at = ?, findings = ?, degraded = ?, incomplete = ?, passes_planned = ?, passes_completed = ?
WHERE id = ?
`, time.Now().Unix(), o.Findings, boolInt(o.Degraded), boolInt(o.Incomplete), o.PassesPlanned, o.PassesCompleted, id)
	if err != nil {
		return fmt.Errorf("store: finish run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: finish run rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("store: finish run: unknown id %d", id)
	}
	return nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) scanOnePublished(ctx context.Context, q querier, query string, args ...any) (PublishedFinding, error) {
	rows, err := s.queryPublished(ctx, q, query, args...)
	if err != nil {
		return PublishedFinding{}, err
	}
	if len(rows) == 0 {
		return PublishedFinding{}, sql.ErrNoRows
	}
	return rows[0], nil
}

func (s *Store) queryPublished(ctx context.Context, q querier, query string, args ...any) ([]PublishedFinding, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublishedFinding
	for rows.Next() {
		p, err := scanPublished(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanPublished(sc interface{ Scan(dest ...any) error }) (PublishedFinding, error) {
	var p PublishedFinding
	var sev, status string
	var publishedAt, claimedAt int64
	if err := sc.Scan(
		&p.ProjectPath, &p.MRIID, &p.Fingerprint, &p.DiscussionID, &p.NoteID,
		&p.Path, &p.Line, &sev, &publishedAt, &p.HeadSHA, &status, &claimedAt,
	); err != nil {
		return PublishedFinding{}, err
	}
	p.Severity = model.Severity(sev)
	p.Status = Status(status)
	if publishedAt > 0 {
		p.PublishedAt = time.Unix(publishedAt, 0).UTC()
	}
	if claimedAt > 0 {
		p.ClaimedAt = time.Unix(claimedAt, 0).UTC()
	}
	return p, nil
}
