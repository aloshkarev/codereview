package store

import (
	"bytes"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

func TestMigrateFromEmptyAndIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openPath(t, path)
	if err := st.Migrate(ctx()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var v int
	if err := st.db.QueryRowContext(ctx(), `SELECT version FROM schema_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != currentSchemaVersion {
		t.Errorf("version = %d, want %d", v, currentSchemaVersion)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer st2.Close()
	if err := st2.Migrate(ctx()); err != nil {
		t.Fatalf("Migrate after re-Open: %v", err)
	}
	if err := st2.db.QueryRowContext(ctx(), `SELECT version FROM schema_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != currentSchemaVersion {
		t.Errorf("version after re-open = %d", v)
	}
}

func TestMigrateRefusesNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openPath(t, path)
	if _, err := st.db.ExecContext(ctx(), `UPDATE schema_version SET version = ?`, currentSchemaVersion+3); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path)
	if err == nil {
		t.Fatal("expected error opening a newer schema")
	}
	if !errors.Is(err, ErrNewerSchema) {
		t.Errorf("error = %v, want ErrNewerSchema", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name path", err)
	}
}

func TestMigrateDoesNotApplyWhenAlreadyCurrent(t *testing.T) {
	st := openTemp(t)
	if _, err := st.db.ExecContext(ctx(), `CREATE TABLE sentinel (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx()); err != nil {
		t.Fatal(err)
	}
	var name string
	err := st.db.QueryRowContext(ctx(), `SELECT name FROM sqlite_master WHERE type='table' AND name='sentinel'`).Scan(&name)
	if err == sql.ErrNoRows {
		t.Fatal("re-Migrate rebuilt the schema and dropped sentinel")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenCurrentSchemaMissingTableErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openPath(t, path)
	if _, err := st.db.ExecContext(ctx(), `DROP TABLE published_findings`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path)
	if err == nil {
		t.Fatal("expected error when a required table is missing at current schema version")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name path", err)
	}
	if !strings.Contains(err.Error(), "published_findings") {
		t.Errorf("error %q does not name missing table", err)
	}
}

func TestOpenUnreadableDatabaseFailsClearly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	st := openPath(t, path)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	_, err := Open(path)
	if err == nil {
		t.Skip("process can read mode 000 files; unreadable case not exercisable here")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name path %q", err, path)
	}
}

func TestMigrateFromV1AddsFindingsPrunedColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	writeSchemaVersionDB(t, path, 1)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v1 database: %v", err)
	}
	defer func() { _ = st.Close() }()
	var v int
	if err := st.db.QueryRowContext(ctx(), `SELECT version FROM schema_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != currentSchemaVersion {
		t.Fatalf("version = %d, want %d", v, currentSchemaVersion)
	}
	var name string
	err = st.db.QueryRowContext(ctx(), `SELECT name FROM pragma_table_info('merge_requests') WHERE name = 'findings_pruned'`).Scan(&name)
	if err != nil {
		t.Fatalf("findings_pruned column missing after v1→current: %v", err)
	}
}

func TestMigrateFromV2AddsTombstoneFingerprints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.db")
	writeSchemaVersionDB(t, path, 2)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2 database: %v", err)
	}
	defer func() { _ = st.Close() }()
	var v int
	if err := st.db.QueryRowContext(ctx(), `SELECT version FROM schema_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != currentSchemaVersion {
		t.Fatalf("version = %d, want %d", v, currentSchemaVersion)
	}
	var name string
	err = st.db.QueryRowContext(ctx(), `SELECT name FROM sqlite_master WHERE type='table' AND name='tombstone_fingerprints'`).Scan(&name)
	if err != nil {
		t.Fatalf("tombstone_fingerprints missing after v2→v3: %v", err)
	}
	err = st.db.QueryRowContext(ctx(), `SELECT name FROM pragma_table_info('merge_requests') WHERE name = 'pruned_fingerprints_recorded'`).Scan(&name)
	if err != nil {
		t.Fatalf("pruned_fingerprints_recorded column missing after v2→v3: %v", err)
	}
}

func TestOpenV2TombstoneDatabaseDoesNotPostUnknownFingerprint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2-tombstone.db")
	writeSchemaVersionDB(t, path, 2)
	db, err := sql.Open("sqlite", fileDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO merge_requests (project_path, mr_iid, last_seen_at, closed, closed_at, findings_pruned)
VALUES ('p', 1, 1, 1, 1, 1)
`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2 tombstone: %v", err)
	}
	defer func() { _ = st.Close() }()
	var logBuf bytes.Buffer
	st.SetLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionReconcile || !decs[0].RecoverOnly {
		t.Fatalf("legacy v2 tombstone = %v recoverOnly=%v, want recover-only (fingerprints were dropped without a list)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
	got := logBuf.String()
	if !strings.Contains(got, "legacy tombstone") || !strings.Contains(got, "p") {
		t.Fatalf("legacy recover-only must be logged: %q", got)
	}

	later := finding("r2", "b.go", "after-retire", 2, model.SeverityMinor)
	second, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h3", Findings: []model.Finding{a, later}})
	if err != nil {
		t.Fatal(err)
	}
	gotAct := map[string]Decision{}
	for _, d := range second {
		gotAct[d.Finding.Fingerprint] = d
	}
	if d := gotAct[later.Fingerprint]; d.Action != ActionPost || d.RecoverOnly {
		t.Fatalf("after first legacy reconcile, new fingerprint = %v recoverOnly=%v, want post (fail-safe retired)", d.Action, d.RecoverOnly)
	}
	if d := gotAct[a.Fingerprint]; d.Action != ActionReconcile || !d.RecoverOnly {
		t.Fatalf("fingerprint seen under legacy recover-only = %v recoverOnly=%v, want recover-only (no blind post)", d.Action, d.RecoverOnly)
	}
}

func TestOpenV2TombstoneMarkOpenPostsNewFinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2-reopen.db")
	writeSchemaVersionDB(t, path, 2)
	db, err := sql.Open("sqlite", fileDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO merge_requests (project_path, mr_iid, last_seen_at, closed, closed_at, findings_pruned)
VALUES ('p', 1, 1, 1, 1, 1)
`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2 tombstone: %v", err)
	}
	defer func() { _ = st.Close() }()
	st.SetLogger(slog.New(slog.DiscardHandler))
	if err := st.MarkOpen(ctx(), "p", 1); err != nil {
		t.Fatal(err)
	}
	if mergeRequestFindingsPruned(t, st, "p", 1) {
		t.Fatal("MarkOpen must clear findings_pruned on a legacy tombstone")
	}
	fresh := finding("r", "a.go", "after-reopen", 1, model.SeverityInfo)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionPost || decs[0].RecoverOnly {
		t.Fatalf("reopened legacy tombstone = %v recoverOnly=%v, want post (RecoverOnly-all retired on MarkOpen)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
}

func TestOpenV2ThenTombstonePostsNewFinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2-live.db")
	writeSchemaVersionDB(t, path, 2)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2: %v", err)
	}
	defer func() { _ = st.Close() }()
	old := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(old, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	fresh := finding("r2", "b.go", "y", 2, model.SeverityMinor)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionPost {
		t.Fatalf("after migrating v2 then tombstoning, new finding = %v, want post", actionsOf(decs))
	}
}

func writeSchemaVersionDB(t *testing.T, path string, version int) {
	t.Helper()
	if version < 1 || version > len(migrations) {
		t.Fatalf("writeSchemaVersionDB: version %d", version)
	}
	db, err := sql.Open("sqlite", fileDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close seed db: %v", err)
		}
	}()
	if _, err := db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < version; v++ {
		for i, stmt := range migrations[v] {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("v%d statement %d: %v", v+1, i, err)
			}
		}
	}
	if _, err := db.Exec(`INSERT INTO schema_version (version) VALUES (?)`, version); err != nil {
		t.Fatal(err)
	}
}
