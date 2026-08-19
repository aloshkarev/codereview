package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	db, err := sql.Open("sqlite", fileDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, stmt := range migrations[0] {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v1 statement %d: %v", i, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO schema_version (version) VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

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
		t.Fatalf("findings_pruned column missing after v1→v2: %v", err)
	}
}
