package gitlab

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

const testProject = "group/project"

func mrTestServer(t *testing.T, mrBody, changesBody []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == "" {
			path = r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(path, "/merge_requests/7/changes"):
			_, _ = w.Write(changesBody)
		case strings.Contains(path, "/merge_requests/7"):
			_, _ = w.Write(mrBody)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestFetchMergeRequest(t *testing.T) {
	srv := mrTestServer(t, testdata(t, "mr.json"), testdata(t, "mr_changes.json"))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	fatalErr(t, "FetchMergeRequest", err)
	if cs.Source != "gitlab" {
		t.Errorf("Source = %q, want gitlab", cs.Source)
	}
	if cs.RepoRoot != "" {
		t.Errorf("RepoRoot = %q, want empty", cs.RepoRoot)
	}
	if cs.ProjectPath != testProject {
		t.Errorf("ProjectPath = %q, want %q", cs.ProjectPath, testProject)
	}
	if cs.MRIID != 7 {
		t.Errorf("MRIID = %d, want 7", cs.MRIID)
	}
	if cs.Title != "Fix greeting" {
		t.Errorf("Title = %q", cs.Title)
	}
	if cs.Description != "Update Hello and add a C++ helper." {
		t.Errorf("Description = %q", cs.Description)
	}
	if cs.SourceBranch != "feature/greet" {
		t.Errorf("SourceBranch = %q", cs.SourceBranch)
	}
	if cs.TargetBranch != "main" {
		t.Errorf("TargetBranch = %q", cs.TargetBranch)
	}
	wantRefs := model.DiffRefs{
		BaseSHA:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		HeadSHA:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		StartSHA: "cccccccccccccccccccccccccccccccccccccccc",
	}
	if cs.Refs != wantRefs {
		t.Errorf("Refs = %+v, want %+v", cs.Refs, wantRefs)
	}

	goFile, ok := cs.FileByNewPath("hello.go")
	if !ok {
		t.Fatal("missing hello.go")
	}
	if goFile.OldPath != "hello.go" || goFile.Kind != model.ChangeModified || goFile.Language != model.LangGo {
		t.Errorf("hello.go: path=%q kind=%q lang=%q", goFile.OldPath, goFile.Kind, goFile.Language)
	}
	if goFile.Binary {
		t.Error("hello.go Binary = true")
	}
	if len(goFile.Hunks) != 1 {
		t.Fatalf("hello.go hunks = %d, want 1", len(goFile.Hunks))
	}
	h := goFile.Hunks[0]
	if h.Header != "@@ -1,5 +1,5 @@" {
		t.Errorf("hello.go header = %q", h.Header)
	}
	if h.OldStart != 1 || h.OldCount != 5 || h.NewStart != 1 || h.NewCount != 5 {
		t.Errorf("hello.go range = -%d,%d +%d,%d", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
	if !goFile.HasNewLine(4) {
		t.Error("hello.go missing added line 4")
	}

	cpp, ok := cs.FileByNewPath("src/app.cpp")
	if !ok {
		t.Fatal("missing src/app.cpp")
	}
	if cpp.Kind != model.ChangeAdded || cpp.Language != model.LangCPP {
		t.Errorf("app.cpp: kind=%q lang=%q", cpp.Kind, cpp.Language)
	}
	if len(cpp.Hunks) != 1 {
		t.Fatalf("app.cpp hunks = %d, want 1", len(cpp.Hunks))
	}
	if cpp.Hunks[0].NewStart != 1 || cpp.Hunks[0].NewCount != 5 {
		t.Errorf("app.cpp range = +%d,%d", cpp.Hunks[0].NewStart, cpp.Hunks[0].NewCount)
	}
	if !cpp.HasNewLine(1) {
		t.Error("app.cpp missing added line 1")
	}

	deleted, ok := fileByOldPath(cs, "gone.py")
	if !ok {
		t.Fatal("missing gone.py")
	}
	if deleted.Kind != model.ChangeDeleted || deleted.Language != model.LangPython {
		t.Errorf("gone.py: kind=%q lang=%q", deleted.Kind, deleted.Language)
	}

	renamed, ok := cs.FileByNewPath("lib/new.go")
	if !ok {
		t.Fatal("missing lib/new.go")
	}
	if renamed.OldPath != "lib/old.go" || renamed.Kind != model.ChangeRenamed {
		t.Errorf("rename: %q -> %q kind=%q", renamed.OldPath, renamed.NewPath, renamed.Kind)
	}

	bin, ok := cs.FileByNewPath("assets/logo.png")
	if !ok {
		t.Fatal("missing assets/logo.png")
	}
	if !bin.Binary {
		t.Error("logo.png Binary = false, want true")
	}
	if len(bin.Hunks) != 0 {
		t.Errorf("logo.png hunks = %d, want 0", len(bin.Hunks))
	}

	vendored, ok := cs.FileByNewPath("vendor/mod.go")
	if !ok {
		t.Fatal("vendored path was dropped; FetchMergeRequest must mark and keep it")
	}
	if !vendored.Vendored {
		t.Error("vendor/mod.go Vendored = false, want true")
	}
	if vendored.Generated {
		t.Error("vendor/mod.go Generated = true, want false (no file content from the API)")
	}
}

func TestFetchMergeRequestEmptyDiffWithoutBinaryFlag(t *testing.T) {
	changes := mustJSON(t, testdata(t, "mr_changes.json"))
	changes["changes"] = []any{
		map[string]any{
			"old_path":     "blob.bin",
			"new_path":     "blob.bin",
			"new_file":     false,
			"renamed_file": false,
			"deleted_file": false,
			"diff":         "",
		},
	}
	body, err := json.Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	srv := mrTestServer(t, testdata(t, "mr.json"), body)
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	fatalErr(t, "FetchMergeRequest", err)
	f, ok := cs.FileByNewPath("blob.bin")
	if !ok {
		t.Fatal("missing blob.bin")
	}
	if !f.Binary {
		t.Error("empty diff with a real path must be treated as binary")
	}
	if len(f.Hunks) != 0 {
		t.Errorf("hunks = %d, want 0", len(f.Hunks))
	}
}

func TestFetchMergeRequestMissingDiffRefs(t *testing.T) {
	raw := mustJSON(t, testdata(t, "mr.json"))
	delete(raw, "diff_refs")
	body, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	srv := mrTestServer(t, body, testdata(t, "mr_changes.json"))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, err = c.FetchMergeRequest(context.Background(), testProject, 7)
	if err == nil {
		t.Fatal("expected error for missing diff_refs")
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestEmptyHeadSHA(t *testing.T) {
	raw := mustJSON(t, testdata(t, "mr.json"))
	raw["diff_refs"] = map[string]any{
		"base_sha":  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"head_sha":  "",
		"start_sha": "cccccccccccccccccccccccccccccccccccccccc",
	}
	body, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	srv := mrTestServer(t, body, testdata(t, "mr_changes.json"))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, err = c.FetchMergeRequest(context.Background(), testProject, 7)
	if err == nil {
		t.Fatal("expected error for empty head_sha")
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestUnauthorizedRedactsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"401 Unauthorized"}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	assertNoToken(t, err)
}

func fileByOldPath(cs *model.ChangeSet, path string) (*model.FileChange, bool) {
	for i := range cs.Files {
		if cs.Files[i].OldPath == path {
			return &cs.Files[i], true
		}
	}
	return nil, false
}
