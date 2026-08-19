package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

const testProject = "group/project"

func mrTestServer(t *testing.T, mrBody, diffsBody []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == "" {
			path = r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(path, "/merge_requests/7/diffs"):
			_, _ = w.Write(diffsBody)
		case strings.Contains(path, "/merge_requests/7"):
			_, _ = w.Write(mrBody)
		default:
			http.NotFound(w, r)
		}
	}))
}

func diffsJSONFromChangesFixture(t *testing.T) []byte {
	t.Helper()
	payload := mustJSON(t, testdata(t, "mr_changes.json"))
	body, err := json.Marshal(payload["changes"])
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestFetchMergeRequest(t *testing.T) {
	srv := mrTestServer(t, testdata(t, "mr.json"), diffsJSONFromChangesFixture(t))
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

func TestFetchMergeRequestEmptyTextDiffIsNotBinary(t *testing.T) {
	cases := []struct {
		name string
		file map[string]any
		path string
		kind model.ChangeKind
	}{
		{
			name: "empty new file",
			file: map[string]any{
				"old_path":     "empty.txt",
				"new_path":     "empty.txt",
				"new_file":     true,
				"renamed_file": false,
				"deleted_file": false,
				"diff":         "",
			},
			path: "empty.txt",
			kind: model.ChangeAdded,
		},
		{
			name: "mode-only chmod",
			file: map[string]any{
				"old_path":     "script.sh",
				"new_path":     "script.sh",
				"new_file":     false,
				"renamed_file": false,
				"deleted_file": false,
				"diff":         "",
			},
			path: "script.sh",
			kind: model.ChangeModified,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := mrTestServer(t, testdata(t, "mr.json"), diffsBody(t, []any{tc.file}))
			t.Cleanup(srv.Close)

			c := newTestClient(t, srv)
			cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
			fatalErr(t, "FetchMergeRequest", err)
			f, ok := cs.FileByNewPath(tc.path)
			if !ok {
				t.Fatalf("missing %s", tc.path)
			}
			if f.Kind != tc.kind {
				t.Errorf("Kind = %q, want %q", f.Kind, tc.kind)
			}
			if f.Binary {
				t.Error("Binary = true, want false for an empty text diff")
			}
			if len(f.Hunks) != 0 {
				t.Errorf("hunks = %d, want 0", len(f.Hunks))
			}
		})
	}
}

func TestFetchMergeRequestBinaryFromDiffPrefix(t *testing.T) {
	srv := mrTestServer(t, testdata(t, "mr.json"), diffsBody(t, []any{
		map[string]any{
			"old_path":     "assets/logo.png",
			"new_path":     "assets/logo.png",
			"new_file":     false,
			"renamed_file": false,
			"deleted_file": false,
			"diff":         "Binary files a/assets/logo.png and b/assets/logo.png differ\n",
		},
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	fatalErr(t, "FetchMergeRequest", err)
	f, ok := cs.FileByNewPath("assets/logo.png")
	if !ok {
		t.Fatal("missing assets/logo.png")
	}
	if !f.Binary {
		t.Error("Binary = false, want true from Binary files prefix")
	}
	if len(f.Hunks) != 0 {
		t.Errorf("hunks = %d, want 0", len(f.Hunks))
	}
}

func TestFetchMergeRequestCollapsedDiffIsHardError(t *testing.T) {
	truncated := diffsBody(t, []any{
		map[string]any{
			"old_path":     "hello.go",
			"new_path":     "hello.go",
			"new_file":     false,
			"renamed_file": false,
			"deleted_file": false,
			"collapsed":    true,
			"too_large":    false,
			"diff":         "",
		},
	})
	assertTruncatedDiffHardError(t, truncated)
}

func TestFetchMergeRequestTooLargeDiffIsHardError(t *testing.T) {
	truncated := diffsBody(t, []any{
		map[string]any{
			"old_path":     "hello.go",
			"new_path":     "hello.go",
			"new_file":     false,
			"renamed_file": false,
			"deleted_file": false,
			"collapsed":    false,
			"too_large":    true,
			"diff":         "",
		},
	})
	assertTruncatedDiffHardError(t, truncated)
}

func assertTruncatedDiffHardError(t *testing.T, body []byte) {
	t.Helper()
	srv := mrTestServer(t, testdata(t, "mr.json"), body)
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	if cs != nil {
		t.Error("ChangeSet must be nil when GitLab truncates the diff")
	}
	assertNoToken(t, err)
	msg := err.Error()
	for _, want := range []string{testProject + "!7", "truncated", "partial"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error missing %q", want)
		}
	}
}

func TestFetchMergeRequestPaginatesDiffs(t *testing.T) {
	page1 := diffsBody(t, []any{
		map[string]any{
			"old_path":     "hello.go",
			"new_path":     "hello.go",
			"new_file":     false,
			"renamed_file": false,
			"deleted_file": false,
			"diff":         "@@ -1,1 +1,1 @@\n-old\n+new\n",
		},
	})
	page2 := diffsBody(t, []any{
		map[string]any{
			"old_path":     "src/app.cpp",
			"new_path":     "src/app.cpp",
			"new_file":     true,
			"renamed_file": false,
			"deleted_file": false,
			"diff":         "@@ -0,0 +1,1 @@\n+int main() { return 0; }\n",
		},
	})
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(path, "/merge_requests/7/diffs"):
			pages = append(pages, r.URL.Query().Get("page"))
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write(page2)
				return
			}
			w.Header().Set("X-Next-Page", "2")
			w.Header().Set("X-Page", "1")
			_, _ = w.Write(page1)
		case strings.Contains(path, "/merge_requests/7"):
			_, _ = w.Write(testdata(t, "mr.json"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	fatalErr(t, "FetchMergeRequest", err)
	if len(pages) != 2 {
		t.Fatalf("diff pages = %v, want 2", pages)
	}
	if _, ok := cs.FileByNewPath("hello.go"); !ok {
		t.Fatal("missing hello.go from page 1")
	}
	if _, ok := cs.FileByNewPath("src/app.cpp"); !ok {
		t.Fatal("missing src/app.cpp from page 2")
	}
}

func TestFetchMergeRequestNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"404 Merge Request Not Found"}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	if cs != nil {
		t.Error("ChangeSet must be nil on 404")
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestDiffs404NamesVersionRequirement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/diffs") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"404 Not Found"}`)
			return
		}
		if strings.Contains(r.URL.Path, "/merge_requests/7") {
			_, _ = w.Write(testdata(t, "mr.json"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	if cs != nil {
		t.Error("ChangeSet must be nil when /diffs is missing")
	}
	if err == nil {
		t.Fatal("expected error naming the GitLab 15.7 requirement")
	}
	if !strings.Contains(err.Error(), "15.7") {
		t.Errorf("error %q does not name GitLab 15.7", err)
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestMalformedDiffsJSON(t *testing.T) {
	srv := mrTestServer(t, testdata(t, "mr.json"), []byte(`[{"diff":`))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	if cs != nil {
		t.Error("ChangeSet must be nil on malformed diffs JSON")
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestEmptyDiffs(t *testing.T) {
	srv := mrTestServer(t, testdata(t, "mr.json"), diffsBody(t, []any{}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	fatalErr(t, "FetchMergeRequest", err)
	if len(cs.Files) != 0 {
		t.Errorf("files = %d, want 0", len(cs.Files))
	}
}

func TestFetchMergeRequestSubgroupProjectPathEscape(t *testing.T) {
	const project = "group/subgroup/project"
	var mrPath, diffsPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(path, "/merge_requests/7/diffs"):
			diffsPath = path
			_, _ = w.Write(diffsJSONFromChangesFixture(t))
		case strings.Contains(path, "/merge_requests/7"):
			mrPath = path
			_, _ = w.Write(testdata(t, "mr.json"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	cs, err := c.FetchMergeRequest(context.Background(), project, 7)
	fatalErr(t, "FetchMergeRequest", err)
	if cs.ProjectPath != project {
		t.Errorf("ProjectPath = %q, want %q", cs.ProjectPath, project)
	}
	wantMR := "/api/v4/projects/group%2Fsubgroup%2Fproject/merge_requests/7"
	wantDiffs := "/api/v4/projects/group%2Fsubgroup%2Fproject/merge_requests/7/diffs"
	if mrPath != wantMR {
		t.Errorf("MR path = %q, want %q", mrPath, wantMR)
	}
	if diffsPath != wantDiffs {
		t.Errorf("diffs path = %q, want %q", diffsPath, wantDiffs)
	}
}

func TestFetchMergeRequestMissingDiffRefs(t *testing.T) {
	raw := mustJSON(t, testdata(t, "mr.json"))
	delete(raw, "diff_refs")
	body, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	srv := mrTestServer(t, body, diffsJSONFromChangesFixture(t))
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
	srv := mrTestServer(t, body, diffsJSONFromChangesFixture(t))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, err = c.FetchMergeRequest(context.Background(), testProject, 7)
	if err == nil {
		t.Fatal("expected error for empty head_sha")
	}
	assertNoToken(t, err)
}

func TestFetchMergeRequestUnauthorizedBodyDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"invalid token `+testToken+`"}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, err := c.FetchMergeRequest(context.Background(), testProject, 7)
	assertNoToken(t, err)
}

func diffsBody(t *testing.T, files []any) []byte {
	t.Helper()
	if files == nil {
		files = []any{}
	}
	body, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func fileByOldPath(cs *model.ChangeSet, path string) (*model.FileChange, bool) {
	for i := range cs.Files {
		if cs.Files[i].OldPath == path {
			return &cs.Files[i], true
		}
	}
	return nil, false
}

func TestMergeRequestStateOpenedClosedMerged(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"iid":7,"state":"opened"}`, "opened"},
		{`{"iid":7,"state":"closed"}`, "closed"},
		{`{"iid":7,"state":"merged"}`, "merged"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tc.body))
		}))
		c := newTestClient(t, srv)
		got, err := c.MergeRequestState(context.Background(), testProject, 7)
		srv.Close()
		fatalErr(t, "MergeRequestState", err)
		if got != tc.want {
			t.Errorf("state=%q want %q", got, tc.want)
		}
	}
}

func TestMergeRequestState404IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"404 Merge Request Not Found"}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv)
	got, err := c.MergeRequestState(context.Background(), testProject, 7)
	assertNoToken(t, err)
	if got != "" {
		t.Fatalf("404 state = %q, want empty (fail-safe, not closed)", got)
	}
	var se *StatusError
	if !errors.As(err, &se) || se.StatusCode != http.StatusNotFound {
		t.Fatalf("404 error = %v, want StatusError 404", err)
	}
}

func TestMergeRequestState401IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"401 Unauthorized"}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv)
	_, err := c.MergeRequestState(context.Background(), testProject, 7)
	assertNoToken(t, err)
}

func TestListMergeRequestDiscussionsStuckPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Page", "1")
		w.Header().Set("X-Next-Page", "1")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv)
	_, err := c.ListMergeRequestDiscussions(context.Background(), testProject, 7)
	assertNoToken(t, err)
	if err == nil || !strings.Contains(err.Error(), "pagination did not advance") {
		t.Fatalf("error = %v, want pagination did not advance", err)
	}
}
