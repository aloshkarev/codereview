package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

func ctx() context.Context { return context.Background() }

func openTemp(t *testing.T) *Store {
	t.Helper()
	return openPath(t, filepath.Join(t.TempDir(), "nested", "state.db"))
}

func openPath(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return st
}

func openCfg(t *testing.T, cfg config.Store) *Store {
	t.Helper()
	st, err := OpenConfig(cfg)
	if err != nil {
		t.Fatalf("OpenConfig: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return st
}

func finding(rule, path, code string, line int, sev model.Severity) model.Finding {
	return model.Finding{
		RuleID:      rule,
		Path:        path,
		Line:        line,
		Severity:    sev,
		Title:       "title",
		Fingerprint: model.ComputeFingerprint(rule, path, code),
	}
}

func TestOpenCreatesMissingParentDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	path := filepath.Join(dir, "state.db")
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("precondition: directory should not exist: %v", err)
	}
	st := openPath(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database file: %v", err)
	}
	if err := st.Ping(ctx()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestOpenPathThatCannotBeCreatedNamesPath(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "state.db")
	_, err := Open(path)
	if err == nil {
		t.Fatal("expected error when parent is a file")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name path %q", err, path)
	}
}

func TestOpenDisabledReturnsError(t *testing.T) {
	off := false
	_, err := OpenConfig(config.Store{Enabled: &off, Path: filepath.Join(t.TempDir(), "x.db")})
	if err == nil {
		t.Fatal("expected error when store is disabled")
	}
	if !errors.Is(err, ErrDisabled) {
		t.Errorf("error = %v, want ErrDisabled", err)
	}
}

func TestOpenMemoryRoundTrip(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory: %v", err)
	}
	defer st.Close()
	f := published(finding("r", "a.go", "x = 1", 3, model.SeverityMajor), "proj", 7, "abc")
	if err := st.RecordPublished(ctx(), f); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "proj", 7, f.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("AlreadyPublished: ok=%v err=%v", ok, err)
	}
	if got.Fingerprint != f.Fingerprint {
		t.Errorf("fingerprint = %q", got.Fingerprint)
	}
}

func published(f model.Finding, project string, iid int, sha string) PublishedFinding {
	return PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  project,
		MRIID:        iid,
		DiscussionID: "d1",
		NoteID:       11,
		Path:         f.Path,
		Line:         f.Line,
		Severity:     f.Severity,
		PublishedAt:  time.Unix(1_700_000_000, 123_000_000),
		HeadSHA:      sha,
	}
}

func TestRecordPublishedRoundTripTruncatesTimestamp(t *testing.T) {
	st := openTemp(t)
	want := published(finding("nilerr", "pkg/a.go", "return err", 10, model.SeverityMinor), "group/proj", 42, "deadbeef")
	if err := st.RecordPublished(ctx(), want); err != nil {
		t.Fatalf("RecordPublished: %v", err)
	}
	got, ok, err := st.AlreadyPublished(ctx(), want.ProjectPath, want.MRIID, want.Fingerprint)
	if err != nil {
		t.Fatalf("AlreadyPublished: %v", err)
	}
	if !ok {
		t.Fatal("expected found")
	}
	if got.Fingerprint != want.Fingerprint || got.ProjectPath != want.ProjectPath || got.MRIID != want.MRIID {
		t.Errorf("identity = %+v", got)
	}
	if got.DiscussionID != want.DiscussionID || got.NoteID != want.NoteID {
		t.Errorf("gitlab ids discussion=%q note=%d", got.DiscussionID, got.NoteID)
	}
	if got.Path != want.Path || got.Line != want.Line || got.Severity != want.Severity {
		t.Errorf("meta path=%q line=%d sev=%s", got.Path, got.Line, got.Severity)
	}
	if got.HeadSHA != want.HeadSHA {
		t.Errorf("sha = %q", got.HeadSHA)
	}
	if !got.PublishedAt.Equal(want.PublishedAt.Truncate(time.Second)) {
		t.Errorf("PublishedAt = %s, want truncated %s", got.PublishedAt, want.PublishedAt.Truncate(time.Second))
	}
}

func TestAlreadyPublishedUnknownFingerprint(t *testing.T) {
	st := openTemp(t)
	_, ok, err := st.AlreadyPublished(ctx(), "p", 1, strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("AlreadyPublished: %v", err)
	}
	if ok {
		t.Fatal("found = true, want false")
	}
}

func TestRecordPublishedUpsertsSameFingerprintNewestSHAWins(t *testing.T) {
	st := openTemp(t)
	f := finding("r", "a.go", "x", 1, model.SeverityInfo)
	first := published(f, "p", 1, "sha1")
	first.DiscussionID = "old"
	if err := st.RecordPublished(ctx(), first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.HeadSHA = "sha2"
	second.DiscussionID = "new"
	second.NoteID = 99
	second.Line = 8
	if err := st.RecordPublished(ctx(), second); err != nil {
		t.Fatal(err)
	}
	all, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("rows = %d, want 1 (upsert, not duplicate)", len(all))
	}
	if all[0].HeadSHA != "sha2" || all[0].DiscussionID != "new" || all[0].Line != 8 {
		t.Errorf("got %+v, want newest sha/discussion/line", all[0])
	}
}

func TestSameFingerprintDifferentMRIsSeparateRow(t *testing.T) {
	st := openTemp(t)
	f := finding("r", "a.go", "x", 1, model.SeverityInfo)
	a := published(f, "p", 1, "s")
	b := published(f, "p", 2, "s")
	b.DiscussionID = "other"
	if err := st.RecordPublished(ctx(), a); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), b); err != nil {
		t.Fatal(err)
	}
	one, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	two, err := st.PublishedFor(ctx(), "p", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || len(two) != 1 {
		t.Fatalf("mr1=%d mr2=%d, want 1 and 1", len(one), len(two))
	}
	if one[0].DiscussionID == two[0].DiscussionID {
		t.Error("expected distinct discussion ids")
	}
}

func TestSummaryNoteIDRoundTrip(t *testing.T) {
	st := openTemp(t)
	_, ok, err := st.SummaryNoteID(ctx(), "p", 3)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected no summary note before set")
	}
	if err := st.SetSummaryNoteID(ctx(), "p", 3, 55); err != nil {
		t.Fatal(err)
	}
	id, ok, err := st.SummaryNoteID(ctx(), "p", 3)
	if err != nil || !ok || id != 55 {
		t.Fatalf("got id=%d ok=%v err=%v, want 55 true nil", id, ok, err)
	}
}

func TestStartFinishRunPersistsFinishedAt(t *testing.T) {
	st := openTemp(t)
	id, err := st.StartRun(ctx(), Run{
		ProjectPath: "p",
		MRIID:       1,
		HeadSHA:     "abc",
		ToolVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	if id == 0 {
		t.Fatal("StartRun returned id 0")
	}
	var finished sql.NullInt64
	if err := st.db.QueryRowContext(ctx(), `SELECT finished_at FROM runs WHERE id = ?`, id).Scan(&finished); err != nil {
		t.Fatal(err)
	}
	if finished.Valid {
		t.Fatal("finished_at set before FinishRun")
	}
	if err := st.FinishRun(ctx(), id, 4); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	var findings int
	if err := st.db.QueryRowContext(ctx(), `SELECT findings, finished_at FROM runs WHERE id = ?`, id).Scan(&findings, &finished); err != nil {
		t.Fatal(err)
	}
	if findings != 4 {
		t.Errorf("findings = %d, want 4", findings)
	}
	if !finished.Valid || finished.Int64 <= 0 {
		t.Fatal("finished_at not set")
	}
}

func TestFinishRunOutcomeStoresHonesty(t *testing.T) {
	st := openTemp(t)
	id, err := st.StartRun(ctx(), Run{ProjectPath: "p", MRIID: 1, HeadSHA: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRunOutcome(ctx(), id, RunOutcome{
		Findings:        0,
		Degraded:        true,
		Incomplete:      true,
		PassesPlanned:   8,
		PassesCompleted: 0,
	}); err != nil {
		t.Fatal(err)
	}
	var degraded, incomplete, planned, completed int
	if err := st.db.QueryRowContext(ctx(), `SELECT degraded, incomplete, passes_planned, passes_completed FROM runs WHERE id = ?`, id).Scan(&degraded, &incomplete, &planned, &completed); err != nil {
		t.Fatal(err)
	}
	if degraded != 1 || incomplete != 1 || planned != 8 || completed != 0 {
		t.Errorf("honesty degraded=%d incomplete=%d planned=%d completed=%d", degraded, incomplete, planned, completed)
	}
}

func TestOpenCorruptDatabaseFailsClearly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(path, []byte("this is not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path)
	if err == nil {
		t.Fatal("expected error for corrupt database")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name path %q", err, path)
	}
	if strings.Contains(strings.ToLower(err.Error()), "no such table") {
		t.Errorf("error looks like an empty schema start: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "this is not sqlite" {
		t.Fatal("Open must not replace a corrupt file with a fresh database")
	}
}

func TestFingerprintMarkerFormat(t *testing.T) {
	fp := model.ComputeFingerprint("r", "a.go", "x")
	m := FingerprintMarker(fp)
	if !strings.Contains(m, fp) || !strings.HasPrefix(m, "<!-- crev:fp=") || !strings.HasSuffix(m, " -->") {
		t.Errorf("marker %q", m)
	}
}
