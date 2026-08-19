package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/pipeline"
	"gitlab.local/tools/codereview/internal/publish"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

const (
	wipeLoop = `	for i := 0; i <= len(xs); i++ {`
	wipeBody = `		xs[i] = 0`
	lintLine = `	n := 42`
)

func discardLog() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func boolPtr(v bool) *bool { return &v }

func testCFG(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.GitLab.URL = "http://127.0.0.1:1"
	cfg.LLM.BaseURL = "http://127.0.0.1:1"
	cfg.Review.CriticEnabled = false
	cfg.Review.Triage.ConsultModel = boolPtr(false)
	cfg.Review.Aggregate.SummaryLLM = boolPtr(false)
	cfg.Review.Architecture.Enabled = boolPtr(false)
	cfg.Store.Path = filepath.Join(t.TempDir(), "state.db")
	cfg.Publish.Artifacts.Dir = t.TempDir()
	return &cfg
}

type fakeAnalyzer struct {
	name     string
	langs    []model.Language
	findings []model.Finding
}

func (f fakeAnalyzer) Name() string { return f.name }

func (f fakeAnalyzer) Supports(lang model.Language) bool {
	if len(f.langs) == 0 {
		return true
	}
	for _, l := range f.langs {
		if l == lang {
			return true
		}
	}
	return false
}

func (f fakeAnalyzer) Run(context.Context, analyzers.Request) (analyzers.Result, error) {
	return analyzers.Result{Analyzer: f.name, Findings: f.findings}, nil
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found in PATH")
	}
}

func gitTestEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=crev-test",
		"GIT_AUTHOR_EMAIL=crev@test.local",
		"GIT_COMMITTER_NAME=crev-test",
		"GIT_COMMITTER_EMAIL=crev@test.local",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	)
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{
		"-C", dir,
		"-c", "commit.gpgsign=false",
		"-c", "user.name=crev-test",
		"-c", "user.email=crev@test.local",
	}, args...)...)
	cmd.Env = gitTestEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.Bytes())
	}
	return strings.TrimSpace(string(out))
}

func initRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	cmd := exec.Command("git", "-c", "init.defaultBranch=main", "init", dir)
	cmd.Env = gitTestEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func wipeRepo(t *testing.T) (dir, revRange string) {
	t.Helper()
	dir = initRepo(t)
	writeFile(t, dir, "pkg/wipe.go", "package pkg\n\nfunc Wipe(xs []int) {\n}\n\nfunc Helper() {\n}\n")
	gitIn(t, dir, "add", "pkg/wipe.go")
	gitIn(t, dir, "commit", "-m", "base")
	writeFile(t, dir, "pkg/wipe.go", "package pkg\n\nfunc Wipe(xs []int) {\n"+wipeLoop+"\n"+wipeBody+"\n	}\n}\n\nfunc Helper() {\n"+lintLine+"\n	_ = n\n}\n")
	gitIn(t, dir, "add", "pkg/wipe.go")
	gitIn(t, dir, "commit", "-m", "wipe")
	return dir, "HEAD~1..HEAD"
}

func emptyDiffRepo(t *testing.T) (dir, revRange string) {
	t.Helper()
	dir = initRepo(t)
	writeFile(t, dir, "pkg/a.go", "package pkg\n")
	gitIn(t, dir, "add", "pkg/a.go")
	gitIn(t, dir, "commit", "-m", "only")
	return dir, "HEAD..HEAD"
}

func analyzerFinding() model.Finding {
	return model.Finding{
		RuleID:      "fake.unused",
		Category:    "analyzer",
		Title:       "unused assigned n",
		Description: "n is assigned and only used to silence the compiler",
		Severity:    model.SeverityMinor,
		Confidence:  1,
		Origin:      model.OriginAnalyzer,
		Tool:        "fake",
		Path:        "pkg/wipe.go",
		Line:        10,
		Fingerprint: model.ComputeFingerprint("fake.unused", "pkg/wipe.go", "unused assigned n"),
	}
}

func reviewJSON() string {
	snippet := strings.TrimSpace(wipeLoop)
	return fmt.Sprintf(
		`{"findings":[{"rule_id":"crev.correctness.off-by-one","title":"off-by-one upper bound","description":"loop uses <= len","severity":"major","confidence":0.82,"path":"pkg/wipe.go","start_line":4,"end_line":4,"evidence":[{"path":"pkg/wipe.go","start_line":4,"end_line":4,"snippet":%q}],"suggestion":"use < len","cwe":"CWE-119"}]}`,
		snippet,
	)
}

func failingGitLab(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected GitLab call: %s %s", r.Method, r.URL.Path)
		http.Error(w, "gitlab must not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLocalDiffProducesReportWritesArtifactsNoGitLab(t *testing.T) {
	dir, rev := wipeRepo(t)
	srv := failingGitLab(t)
	cfg := testCFG(t)
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.Project = ""

	fake := llm.NewFake(map[string]string{"review": reviewJSON()})
	opts := ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: fake,
			Analyzers: []analyzers.Analyzer{fakeAnalyzer{name: "fake", findings: []model.Finding{analyzerFinding()}}},
			GitLab:    mustGitLab(t, srv),
		},
	}
	rep, out, err := Review(context.Background(), cfg, opts, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if rep == nil {
		t.Fatal("nil report")
	}
	if len(out.ArtifactsWritten) != 3 {
		t.Fatalf("artifacts = %v, want 3", out.ArtifactsWritten)
	}
	if rep.GeneratedAt.IsZero() {
		t.Fatal("GeneratedAt is zero; aggregate must stamp it (app must not paper over)")
	}
	for _, p := range out.ArtifactsWritten {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing artifact %s: %v", p, err)
		}
	}
}

func TestLocalDiffCarriesAnalyzerAndLLMFindings(t *testing.T) {
	dir, rev := wipeRepo(t)
	srv := failingGitLab(t)
	cfg := testCFG(t)
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.Project = ""

	fake := llm.NewFake(map[string]string{"review": reviewJSON()})
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: fake,
			Analyzers: []analyzers.Analyzer{fakeAnalyzer{name: "fake", findings: []model.Finding{analyzerFinding()}}},
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	var sawAnalyzer, sawLLM bool
	for _, f := range rep.Findings {
		if f.Origin == model.OriginAnalyzer && f.RuleID == "fake.unused" && f.Line == 10 {
			sawAnalyzer = true
		}
		if f.Origin == model.OriginLLM && f.RuleID == "crev.correctness.off-by-one" && f.Line == 4 {
			sawLLM = true
			if !f.Verified {
				t.Errorf("LLM finding not verified: %+v", f)
			}
		}
	}
	if !sawAnalyzer {
		t.Fatalf("analyzer finding missing from report: %+v", titles(rep))
	}
	if !sawLLM {
		t.Fatalf("LLM finding missing from report: %+v", titles(rep))
	}
}

func titles(rep *report.Report) []string {
	if rep == nil {
		return nil
	}
	out := make([]string, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		out = append(out, fmt.Sprintf("%s:%s:%d", f.Origin, f.RuleID, f.Line))
	}
	return out
}

func TestMRRunIngestsAndPublishes(t *testing.T) {
	dir, _ := wipeRepo(t)
	writeFile(t, dir, "hello.go", "package hello\n\nfunc Hello() string {\n\treturn \"hello, world\"\n}\n")
	mrBody, err := os.ReadFile(filepath.Join("..", "..", "test", "testdata", "gitlab", "mr.json"))
	if err != nil {
		t.Fatalf("mr.json: %v", err)
	}
	changesBody, err := os.ReadFile(filepath.Join("..", "..", "test", "testdata", "gitlab", "mr_changes.json"))
	if err != nil {
		t.Fatalf("mr_changes.json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(changesBody, &payload); err != nil {
		t.Fatalf("mr_changes.json: %v", err)
	}
	diffsBody, err := json.Marshal(payload["changes"])
	if err != nil {
		t.Fatalf("mr diffs: %v", err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		p := r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(p, "/merge_requests/7/diffs"):
			_, _ = w.Write(diffsBody)
		case strings.Contains(p, "/merge_requests/7") && r.Method == http.MethodGet && !strings.Contains(p, "/notes") && !strings.Contains(p, "/discussions"):
			_, _ = w.Write(mrBody)
		case r.Method == http.MethodPost && strings.Contains(p, "/discussions") && !strings.Contains(p, "/notes"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"disc-1","notes":[{"id":42,"body":"ok"}]}`))
		case r.Method == http.MethodPost && strings.Contains(p, "/notes"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":99,"body":"summary"}`))
		case r.Method == http.MethodPost && strings.Contains(p, "/statuses/"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1,"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"success","name":"crev"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/discussions"):
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := testCFG(t)
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.Project = "group/project"
	helloSnippet := `return "hello, world"`
	body := fmt.Sprintf(
		`{"findings":[{"rule_id":"crev.correctness.greeting","title":"greeting rewrite","description":"return text changed","severity":"minor","confidence":0.7,"path":"hello.go","start_line":4,"end_line":4,"evidence":[{"path":"hello.go","start_line":4,"end_line":4,"snippet":%q}],"suggestion":"ok","cwe":"CWE-1004"}]}`,
		helloSnippet,
	)
	st, err := store.Open(cfg.Store.Path)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cl := mustGitLab(t, srv)
	rep, out, err := Review(context.Background(), cfg, ReviewOptions{
		Project:  "group/project",
		MRIID:    7,
		RepoRoot: dir,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": body}),
			GitLab:    cl,
			Store:     st,
			Publisher: publish.NewGitLab(cl, st, cfg.Publish, discardLog()),
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if rep == nil || rep.MRIID != 7 || rep.ProjectPath != "group/project" {
		t.Fatalf("report identity: path=%q iid=%d", rep.ProjectPath, rep.MRIID)
	}
	if hits.Load() == 0 {
		t.Fatal("GitLab was never called")
	}
	if out.SummaryNoteID == 0 && out.InlineCreated == 0 && out.CommitStatus == "" {
		t.Fatalf("empty publish outcome: %+v", out)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Change == nil || rep.Change.RepoRoot != abs {
		got := ""
		if rep.Change != nil {
			got = rep.Change.RepoRoot
		}
		t.Fatalf("Change.RepoRoot = %q, want abs --repo %q", got, abs)
	}
}

func TestExitCodeEveryGateAndExecutionError(t *testing.T) {
	find := func(sev model.Severity) *report.Report {
		return &report.Report{Findings: []model.Finding{{
			RuleID: "x", Title: "t", Severity: sev, Path: "a.go", Line: 1,
			Fingerprint: "fp",
		}}}
	}
	empty := &report.Report{}
	degraded := &report.Report{Degraded: true}
	incomplete := &report.Report{Incomplete: true}
	gates := []string{"info", "minor", "major", "critical", "blocker"}
	ranks := []model.Severity{
		model.SeverityInfo, model.SeverityMinor, model.SeverityMajor,
		model.SeverityCritical, model.SeverityBlocker,
	}

	for i, gate := range gates {
		if got := ExitCode(empty, gate); got != 0 {
			t.Errorf("empty vs %s = %d, want 0", gate, got)
		}
		if i > 0 {
			below := ranks[i-1]
			if got := ExitCode(find(below), gate); got != 0 {
				t.Errorf("ExitCode(%s vs %s) = %d, want 0", below, gate, got)
			}
		}
		if got := ExitCode(find(ranks[i]), gate); got != 1 {
			t.Errorf("ExitCode(%s vs %s) = %d, want 1 (meets gate)", ranks[i], gate, got)
		}
		if i+1 < len(ranks) {
			if got := ExitCode(find(ranks[i+1]), gate); got != 1 {
				t.Errorf("ExitCode(%s vs %s) = %d, want 1 (above gate)", ranks[i+1], gate, got)
			}
		}
	}
	if got := ExitCode(find(model.SeverityBlocker), "none"); got != 0 {
		t.Errorf("blocker vs none = %d, want 0", got)
	}
	if got := ExitCode(empty, "none"); got != 0 {
		t.Errorf("empty vs none = %d, want 0", got)
	}
	if got := ExitCode(empty, ""); got != 0 {
		t.Errorf("empty vs omitted = %d, want 0", got)
	}
	if got := ExitCode(degraded, "critical"); got != 1 {
		t.Errorf("degraded vs critical = %d, want 1", got)
	}
	if got := ExitCode(degraded, "none"); got != 1 {
		t.Errorf("degraded vs none = %d, want 1", got)
	}
	if got := ExitCode(incomplete, "critical"); got != 1 {
		t.Errorf("incomplete vs critical = %d, want 1", got)
	}
	if got := ExitCode(nil, "critical"); got != 2 {
		t.Errorf("nil report = %d, want 2", got)
	}
	if got := ExitCode(find(model.SeverityInfo), "not-a-gate"); got != 2 {
		t.Errorf("unknown fail-on = %d, want 2", got)
	}
	if got := ExitCode(find(model.SeverityInfo), "banana"); got != 2 {
		t.Errorf("unknown banana = %d, want 2", got)
	}
	if got := ExitCode(empty, "CRITICAL"); got != 0 {
		t.Errorf("empty vs CRITICAL = %d, want 0 (normalise before compare)", got)
	}
	if got := ExitCode(find(model.SeverityCritical), "CRITICAL"); got != 1 {
		t.Errorf("critical finding vs CRITICAL = %d, want 1", got)
	}
}

func TestStagesRunInDocumentedOrder(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	var names []string
	_, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer:  llm.NewFake(map[string]string{"review": `{"findings":[]}`}),
			StageNames: &names,
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	want := []string{"triage", "review", "architecture", "verify", "aggregate"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("stages = %v, want %v", names, want)
	}
}

func TestStageErrorAbortsNamingTheStage(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	_, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": `{"findings":[]}`}),
			Stages:    []pipeline.Stage{failStage{name: "triage"}},
		},
	}, discardLog())
	if err == nil {
		t.Fatal("expected stage error")
	}
	if !strings.Contains(err.Error(), "triage") {
		t.Fatalf("error %q does not name the stage", err)
	}
}

type failStage struct{ name string }

func (f failStage) Name() string { return f.name }
func (f failStage) Run(context.Context, *pipeline.State) error {
	return errors.New("injected failure")
}

func TestDryRunPerformsNoWrites(t *testing.T) {
	dir, rev := wipeRepo(t)
	srv := failingGitLab(t)
	cfg := testCFG(t)
	cfg.GitLab.URL = srv.URL
	cfg.GitLab.Project = ""
	artDir := cfg.Publish.Artifacts.Dir
	storePath := cfg.Store.Path

	_, out, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		DryRun:    true,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": reviewJSON()}),
			Analyzers: []analyzers.Analyzer{fakeAnalyzer{name: "fake", findings: []model.Finding{analyzerFinding()}}},
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if len(out.ArtifactsWritten) != 0 {
		t.Fatalf("dry-run wrote artifacts %v", out.ArtifactsWritten)
	}
	ents, _ := os.ReadDir(artDir)
	if len(ents) != 0 {
		t.Fatalf("artifact dir not empty: %v", ents)
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created store at %s: %v", storePath, err)
	}
}

func TestEmptyDiffDoesNotCrash(t *testing.T) {
	dir, rev := emptyDiffRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps:      Deps{Completer: llm.NewFake(map[string]string{"review": `{"findings":[]}`})},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if rep == nil {
		t.Fatal("nil report")
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("findings = %v", titles(rep))
	}
}

func TestNoFindingsExitsCleanly(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps:      Deps{Completer: llm.NewFake(map[string]string{"review": `{"findings":[]}`})},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if ExitCode(rep, "critical") != 0 {
		t.Fatalf("exit = %d, want 0 for a complete empty review", ExitCode(rep, "critical"))
	}
	if ExitCode(rep, "info") != 0 {
		t.Fatalf("exit vs info = %d, want 0 for a complete empty review", ExitCode(rep, "info"))
	}
}

func TestContextCancelAbortsPromptly(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	slow := &blockingLLM{started: started}
	go func() {
		<-started
		cancel()
	}()
	start := time.Now()
	_, _, err := Review(ctx, cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps:      Deps{Completer: slow},
	}, discardLog())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") && !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("error = %v, want canceled", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("cancel took %s, want prompt abort", elapsed)
	}
}

func TestResolveProjectPrecedence(t *testing.T) {
	if got := ResolveProject("flag", "cfg", "ci"); got != "flag" {
		t.Errorf("flag wins: %q", got)
	}
	if got := ResolveProject("", "cfg", "ci"); got != "cfg" {
		t.Errorf("config wins: %q", got)
	}
	if got := ResolveProject("", "", "ci"); got != "ci" {
		t.Errorf("CI_PROJECT_PATH wins: %q", got)
	}
	if got := ResolveProject("", "", ""); got != "" {
		t.Errorf("empty: %q", got)
	}
}

func TestReviewRejectsBothMRAndDiff(t *testing.T) {
	cfg := testCFG(t)
	_, _, err := Review(context.Background(), cfg, ReviewOptions{MRIID: 7, DiffRange: "HEAD~1..HEAD"}, discardLog())
	if err == nil || !strings.Contains(err.Error(), "--mr") || !strings.Contains(err.Error(), "--diff") {
		t.Fatalf("error = %v, want both flags rejected", err)
	}
}

func TestReviewRejectsNeitherMRNorDiff(t *testing.T) {
	cfg := testCFG(t)
	_, _, err := Review(context.Background(), cfg, ReviewOptions{}, discardLog())
	if err == nil || !strings.Contains(err.Error(), "--mr") || !strings.Contains(err.Error(), "--diff") {
		t.Fatalf("error = %v, want neither-flag message", err)
	}
}

type blockingLLM struct {
	started chan struct{}
	once    sync.Once
}

func (b *blockingLLM) Complete(ctx context.Context, _ llm.Request) (llm.Response, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
}
func (b *blockingLLM) Usage() llm.Usage { return llm.Usage{} }
func (b *blockingLLM) Close() error     { return nil }

func mustGitLab(t *testing.T, srv *httptest.Server) *gitlab.Client {
	t.Helper()
	cl, err := gitlab.New(config.GitLab{URL: srv.URL, Timeout: config.Duration(5 * time.Second)}, "glpat-test-token-not-secret")
	if err != nil {
		t.Fatalf("gitlab.New: %v", err)
	}
	return cl
}

func TestFormatJSONRoundTripRenders(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": reviewJSON()}),
			Analyzers: []analyzers.Analyzer{fakeAnalyzer{name: "fake", findings: []model.Finding{analyzerFinding()}}},
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"findings"`)) || !bytes.Contains(raw, []byte(`"rule_id"`)) {
		t.Fatalf("stored JSON is not snake_case:\n%s", raw)
	}
	got, err := report.DecodeJSON(raw)
	if err != nil {
		t.Fatalf("DecodeJSON: %v", err)
	}
	md1 := report.Markdown(rep)
	md2 := report.Markdown(got)
	if md1 != md2 {
		t.Fatalf("markdown drifted after round-trip")
	}
	cq1, err := report.CodeClimate(rep)
	if err != nil {
		t.Fatal(err)
	}
	cq2, err := report.CodeClimate(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cq1, cq2) {
		t.Fatalf("code climate drifted")
	}
}

func TestDecodeJSONRejectsTruncated(t *testing.T) {
	_, err := report.DecodeJSON([]byte(`{"findings":[`))
	if err == nil {
		t.Fatal("truncated JSON succeeded")
	}
	_, err = report.DecodeJSON([]byte(`{}`))
	if err == nil {
		t.Fatal("empty object succeeded")
	}
	_ = io.Discard
}

func TestAnalyzersSkippedReachesReport(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": `{"findings":[]}`}),
			Analyzers: []analyzers.Analyzer{
				fakeAnalyzer{name: "clippy", langs: []model.Language{model.LangRust}},
				fakeAnalyzer{name: "govet", langs: []model.Language{model.LangGo}, findings: []model.Finding{analyzerFinding()}},
			},
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if !containsName(rep.Stats.AnalyzersSkipped, "clippy") {
		t.Fatalf("AnalyzersSkipped = %v, want clippy", rep.Stats.AnalyzersSkipped)
	}
	if !containsName(rep.Stats.AnalyzersRun, "govet") {
		t.Fatalf("AnalyzersRun = %v, want govet", rep.Stats.AnalyzersRun)
	}
}

func TestRequiredAnalyzerErrorDegrades(t *testing.T) {
	dir, rev := wipeRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps: Deps{
			Completer: llm.NewFake(map[string]string{"review": `{"findings":[]}`}),
			Analyzers: []analyzers.Analyzer{requiredFailAnalyzer{name: "govet"}},
		},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if !rep.Degraded {
		t.Fatal("required analyzer error must degrade the report")
	}
	if ExitCode(rep, "none") != 1 {
		t.Fatalf("exit = %d, want 1", ExitCode(rep, "none"))
	}
}

func TestMRRequiresGitLabURL(t *testing.T) {
	cfg := testCFG(t)
	cfg.GitLab.URL = ""
	_, _, err := Review(context.Background(), cfg, ReviewOptions{
		Project:  "group/project",
		MRIID:    7,
		RepoRoot: t.TempDir(),
	}, discardLog())
	if err == nil || !strings.Contains(err.Error(), "gitlab.url") {
		t.Fatalf("error = %v, want gitlab.url required for --mr", err)
	}
}

func TestArchitectureFindingIsVerifiedInWiredPipeline(t *testing.T) {
	dir, rev := archGitRepo(t)
	cfg := testCFG(t)
	cfg.GitLab.Project = ""
	cfg.Review.Architecture.Enabled = boolPtr(true)
	openSig := "func Open() (Handle, error) {"
	callerLine := "if err := api.Open(); err != nil {"
	archJSON := fmt.Sprintf(
		`{"findings":[{"rule_id":"crev.architecture.api-break","title":"Open signature break","description":"Open now returns (Handle, error); if err := api.Open() still unpacks a single error and would not compile.","severity":"major","confidence":0.9,"path":"cmd/app/main.go","start_line":6,"end_line":6,"evidence":[{"path":"internal/api/open.go","start_line":5,"end_line":5,"snippet":%q},{"path":"cmd/app/main.go","start_line":6,"end_line":6,"snippet":%q}],"suggestion":"update callers","cwe":""}]}`,
		openSig, callerLine,
	)
	fake := llm.NewFake(map[string]string{
		"review":       `{"findings":[]}`,
		"architecture": archJSON,
	})
	rep, _, err := Review(context.Background(), cfg, ReviewOptions{
		DiffRange: rev,
		RepoRoot:  dir,
		Deps:      Deps{Completer: fake},
	}, discardLog())
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	var saw bool
	for _, f := range rep.Findings {
		if f.RuleID == "crev.architecture.api-break" && f.Verified {
			saw = true
			break
		}
	}
	if !saw {
		t.Fatalf("architecture finding not verified in report: %+v notes=%v", titles(rep), rep.Notes)
	}
}

func containsName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

type requiredFailAnalyzer struct{ name string }

func (r requiredFailAnalyzer) Name() string { return r.name }

func (r requiredFailAnalyzer) Supports(model.Language) bool { return true }

func (r requiredFailAnalyzer) Run(context.Context, analyzers.Request) (analyzers.Result, error) {
	return analyzers.Result{Analyzer: r.name, Required: true, Err: errors.New("exit 101")}, nil
}

func archGitRepo(t *testing.T) (dir, rev string) {
	t.Helper()
	dir = initRepo(t)
	writeFile(t, dir, "internal/api/open.go", "package api\n\ntype Handle struct{}\n\nfunc Open() error {\n\treturn nil\n}\n")
	writeFile(t, dir, "cmd/app/main.go", "package main\n\nimport \"example.com/demo/internal/api\"\n\nfunc main() {\n\tif err := api.Open(); err != nil {\n\t\treturn\n\t}\n}\n")
	writeFile(t, dir, "cmd/app/noise.go", "package main\n\nimport \"fmt\"\n\nfunc noise() {\n\tfmt.Println(\"ready\")\n}\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-m", "base")
	writeFile(t, dir, "internal/api/open.go", "package api\n\ntype Handle struct{}\n\nfunc Open() (Handle, error) {\n\treturn Handle{}, nil\n}\n")
	gitIn(t, dir, "add", "internal/api/open.go")
	gitIn(t, dir, "commit", "-m", "break Open")
	return dir, "HEAD~1..HEAD"
}
