package app

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/store"

	_ "modernc.org/sqlite"
)

func TestDoctorAnalyzerPresentMissingSkipped(t *testing.T) {
	cfg := testCFG(t)
	trueV := true
	cfg.Analyzers = []config.Analyzer{
		{Name: "present", Command: os.Args[0], Format: "govet-text", Optional: true},
		{Name: "missing-optional", Command: "crev-no-such-analyzer-bin", Format: "govet-text", Optional: true},
		{Name: "missing-required", Command: "crev-no-such-required-bin", Format: "govet-text", Optional: false},
	}
	cfg.Review.Architecture.Enabled = &trueV
	res := Doctor(context.Background(), cfg, discardLog())
	present := checkByName(res, "analyzer:present")
	if present.Skipped || !present.OK {
		t.Errorf("present: %+v", present)
	}
	opt := checkByName(res, "analyzer:missing-optional")
	if !opt.Skipped {
		t.Errorf("optional missing should be skipped: %+v", opt)
	}
	req := checkByName(res, "analyzer:missing-required")
	if req.OK || req.Skipped {
		t.Errorf("required missing should fail: %+v", req)
	}
	if res.OK {
		t.Error("Doctor.OK true despite required analyzer missing")
	}
}

func TestDoctorLLMEndpointPassFail(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	t.Cleanup(okSrv.Close)
	cfg := testCFG(t)
	cfg.LLM.BaseURL = okSrv.URL + "/v1"
	cfg.GitLab.TokenEnv = "CREV_TEST_NO_TOKEN"
	res := Doctor(context.Background(), cfg, discardLog())
	llmCheck := checkByName(res, "llm")
	if !llmCheck.OK {
		t.Fatalf("llm reachable: %+v", llmCheck)
	}

	cfg.LLM.BaseURL = "http://127.0.0.1:1/v1"
	res = Doctor(context.Background(), cfg, discardLog())
	llmCheck = checkByName(res, "llm")
	if llmCheck.OK || llmCheck.Skipped {
		t.Fatalf("llm down should fail: %+v", llmCheck)
	}
	if res.OK {
		t.Error("OK true with LLM down")
	}
}

func TestDoctorGitLabTokenAndAPI(t *testing.T) {
	t.Setenv("CREV_TEST_GITLAB_TOKEN", "glpat-doctor-secret-do-not-print")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "version") {
			_, _ = w.Write([]byte(`{"version":"16.0","revision":"abc"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := testCFG(t)
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.TokenEnv = "CREV_TEST_GITLAB_TOKEN"
	res := Doctor(context.Background(), cfg, discardLog())
	tok := checkByName(res, "gitlab.token")
	api := checkByName(res, "gitlab.api")
	if !tok.OK {
		t.Errorf("token: %+v", tok)
	}
	if !api.OK {
		t.Errorf("api: %+v", api)
	}
	dump := doctorDump(res)
	if strings.Contains(dump, "glpat-doctor-secret-do-not-print") {
		t.Fatalf("token leaked in doctor output:\n%s", dump)
	}

	cfg.GitLab.TokenEnv = "CREV_TEST_NO_TOKEN"
	res = Doctor(context.Background(), cfg, discardLog())
	tok = checkByName(res, "gitlab.token")
	if tok.OK {
		t.Errorf("missing token should fail: %+v", tok)
	}
	if strings.Contains(doctorDump(res), "glpat-doctor-secret-do-not-print") {
		t.Fatal("token leaked after env change")
	}
}

func TestDoctorGitLabOlderThanDiffsAPIFails(t *testing.T) {
	t.Setenv("CREV_TEST_GITLAB_TOKEN", "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "models") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		if strings.Contains(r.URL.Path, "version") {
			_, _ = w.Write([]byte(`{"version":"15.6.1-ee","revision":"old"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := testCFG(t)
	cfg.LLM.BaseURL = srv.URL + "/v1"
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.TokenEnv = "CREV_TEST_GITLAB_TOKEN"
	res := Doctor(context.Background(), cfg, discardLog())
	api := checkByName(res, "gitlab.api")
	if api.OK || api.Skipped {
		t.Fatalf("old GitLab should fail gitlab.api: %+v", api)
	}
	if !strings.Contains(api.Detail, "15.7") {
		t.Errorf("detail %q does not name the 15.7 requirement", api.Detail)
	}
	if res.OK {
		t.Fatal("Doctor.OK true on GitLab older than 15.7")
	}
}

func TestDoctorStoreWritableAndReadOnly(t *testing.T) {
	cfg := testCFG(t)
	res := Doctor(context.Background(), cfg, discardLog())
	st := checkByName(res, "store")
	if !st.OK {
		t.Fatalf("writable store: %+v", st)
	}

	ro := t.TempDir()
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	cfg.Store.Path = filepath.Join(ro, "state.db")
	res = Doctor(context.Background(), cfg, discardLog())
	st = checkByName(res, "store")
	if st.OK {
		t.Fatalf("read-only store should fail: %+v", st)
	}
	if res.OK {
		t.Error("OK true with unwritable store")
	}
}

func TestDoctorStoreDisabledIsSkipped(t *testing.T) {
	cfg := testCFG(t)
	cfg.Store.Enabled = boolPtr(false)
	res := Doctor(context.Background(), cfg, discardLog())
	st := checkByName(res, "store")
	if !st.Skipped {
		t.Fatalf("disabled store should skip: %+v", st)
	}
	if checkExists(res, "store.legacy_tombstones") {
		t.Fatal("disabled store must not probe legacy tombstones")
	}
}

func TestDoctorReportsLegacyTombstones(t *testing.T) {
	cfg := testCFG(t)
	st, err := store.Open(cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkClosed(context.Background(), "group/proj", 9); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(cfg.Store.Path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE merge_requests SET findings_pruned = 1, pruned_fingerprints_recorded = 0 WHERE project_path = ? AND mr_iid = ?`, "group/proj", 9); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	res := Doctor(context.Background(), cfg, discardLog())
	legacy := checkByName(res, "store.legacy_tombstones")
	if !legacy.OK {
		t.Fatalf("legacy tombstones must not fail doctor: %+v", legacy)
	}
	if !strings.Contains(legacy.Detail, "1") || !strings.Contains(legacy.Detail, "recover-only") {
		t.Fatalf("detail must name the count and the fail-safe: %+v", legacy)
	}
	if !strings.Contains(legacy.Detail, "pruned_fingerprints_recorded") {
		t.Fatalf("detail must include the operator SQL hint: %+v", legacy)
	}
}

func TestDoctorTreeSitterParses(t *testing.T) {
	res := Doctor(context.Background(), testCFG(t), discardLog())
	ts := checkByName(res, "tree-sitter")
	if !ts.OK || ts.Skipped {
		t.Fatalf("tree-sitter: %+v", ts)
	}
}

func TestDoctorMCPOptional(t *testing.T) {
	cfg := testCFG(t)
	cfg.Context.Providers = []config.ContextProvider{
		{Type: "builtin", Name: "treesitter", Enabled: true},
		{Type: "mcp", Name: "codecortex", Command: "crev-no-mcp-binary", Enabled: true, Tools: []string{"get_patch_context"}},
		{Type: "mcp", Name: "off", Command: "also-missing", Enabled: false},
	}
	res := Doctor(context.Background(), cfg, discardLog())
	if checkExists(res, "mcp:treesitter") || checkExists(res, "mcp:off") {
		t.Fatalf("builtin/disabled providers should not be MCP checks: %s", doctorDump(res))
	}
	mcp := checkByName(res, "mcp:codecortex")
	if !mcp.Skipped {
		t.Fatalf("missing MCP should skip: %+v", mcp)
	}
}

func TestDoctorNilConfig(t *testing.T) {
	res := Doctor(context.Background(), nil, discardLog())
	if res.OK {
		t.Fatal("nil config should not be OK")
	}
	cfg := checkByName(res, "config")
	if cfg.OK {
		t.Fatalf("config check: %+v", cfg)
	}
}

func TestDoctorUnreachableDoesNotHang(t *testing.T) {
	cfg := testCFG(t)
	cfg.LLM.BaseURL = "http://203.0.113.1:9/v1"
	cfg.LLM.Timeout = config.Duration(time.Hour)
	cfg.GitLab.URL = "http://203.0.113.1:9"
	cfg.GitLab.Timeout = config.Duration(time.Hour)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	res := Doctor(ctx, cfg, discardLog())
	if time.Since(start) > 6*time.Second {
		t.Fatalf("doctor hung: %s", time.Since(start))
	}
	if res.OK {
		t.Fatal("unreachable endpoints should not be OK")
	}
}

func TestDoctorOptionalFailureDoesNotClearOKWhenOnlyOptionalFails(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "models") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		if strings.Contains(r.URL.Path, "version") {
			_, _ = w.Write([]byte(`{"version":"16.0.0","revision":"x"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(okSrv.Close)
	t.Setenv("CREV_TEST_GITLAB_TOKEN", "tok")
	cfg := testCFG(t)
	cfg.LLM.BaseURL = okSrv.URL + "/v1"
	cfg.GitLab.URL = okSrv.URL
	cfg.GitLab.TokenEnv = "CREV_TEST_GITLAB_TOKEN"
	cfg.Analyzers = []config.Analyzer{
		{Name: "semgrep", Command: "crev-no-semgrep", Format: "sarif", Optional: true},
	}
	res := Doctor(context.Background(), cfg, discardLog())
	opt := checkByName(res, "analyzer:semgrep")
	if !opt.Skipped {
		t.Fatalf("optional analyzer: %+v", opt)
	}
	if !res.OK {
		t.Fatalf("OK false when only optional checks skipped: %s", doctorDump(res))
	}
}

func checkByName(res DoctorResult, name string) Check {
	for _, c := range res.Checks {
		if c.Name == name {
			return c
		}
	}
	return Check{Name: name, Detail: "missing check"}
}

func checkExists(res DoctorResult, name string) bool {
	for _, c := range res.Checks {
		if c.Name == name {
			return true
		}
	}
	return false
}

func doctorDump(res DoctorResult) string {
	var b strings.Builder
	for _, c := range res.Checks {
		b.WriteString(c.Name)
		b.WriteByte(' ')
		b.WriteString(c.Detail)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestDoctorClippyProbesClippyNotCargo(t *testing.T) {
	cfg := testCFG(t)
	cfg.Analyzers = []config.Analyzer{{
		Name:     "clippy",
		Command:  "cargo",
		Args:     []string{"clippy", "--message-format=json"},
		Format:   "clippy-json",
		Optional: true,
	}}
	res := Doctor(context.Background(), cfg, discardLog())
	c := checkByName(res, "analyzer:clippy")
	if strings.Contains(c.Detail, "present at") && !strings.Contains(c.Detail, "clippy") {
		t.Fatalf("clippy doctor must not treat cargo as clippy: %+v", c)
	}
}
