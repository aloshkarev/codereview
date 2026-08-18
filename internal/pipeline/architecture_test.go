package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

const (
	archAPIPath    = "internal/api/open.go"
	archCallerPath = "cmd/app/main.go"
	archNoisePath  = "cmd/app/noise.go"
	archOpenSig    = "func Open() (Handle, error) {"
	archCallerLine = "\tif err := api.Open(); err != nil {"
	archNoiseLine  = "\tfmt.Println(\"ready\")"
)

func archAPIFile() string {
	return "package api\n\n" +
		"type Handle struct{}\n\n" +
		archOpenSig + "\n" +
		"\treturn Handle{}, nil\n" +
		"}\n"
}

func archCallerFile() string {
	return "package main\n\n" +
		"import \"example.com/demo/internal/api\"\n\n" +
		"func main() {\n" +
		archCallerLine + "\n" +
		"\t\treturn\n" +
		"\t}\n" +
		"}\n"
}

func archNoiseFile() string {
	return "package main\n\n" +
		"import \"fmt\"\n\n" +
		"func noise() {\n" +
		archNoiseLine + "\n" +
		"}\n"
}

func writeArchRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	return root
}

func defaultArchRepo(t *testing.T) string {
	t.Helper()
	return writeArchRepo(t, map[string]string{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
		archNoisePath:  archNoiseFile(),
	})
}

func archParser(t *testing.T) *lang.Parser {
	t.Helper()
	p := lang.NewParser()
	t.Cleanup(p.Close)
	return p
}

func archIndex(t *testing.T, root string) *revctx.Index {
	t.Helper()
	idx, err := revctx.BuildIndex(context.Background(), root, archParser(t), revctx.IndexOptions{})
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	return idx
}

func openSignatureHunk() model.Hunk {
	return model.Hunk{
		OldStart: 5,
		OldCount: 1,
		NewStart: 5,
		NewCount: 1,
		Lines: []model.Line{
			{Kind: model.LineRemoved, OldLine: 5, Text: "func Open() error {"},
			{Kind: model.LineAdded, NewLine: 5, Text: archOpenSig},
		},
	}
}

func archChange(root string) *model.ChangeSet {
	return &model.ChangeSet{
		Title:    "change Open signature",
		RepoRoot: root,
		Files: []model.FileChange{{
			OldPath:  archAPIPath,
			NewPath:  archAPIPath,
			Kind:     model.ChangeModified,
			Language: model.LangGo,
			Hunks:    []model.Hunk{openSignatureHunk()},
		}},
	}
}

func archState(root string) *State {
	return &State{
		Change:    archChange(root),
		Plan:      &Plan{},
		ReviewRun: &ReviewRun{},
	}
}

func archCfg(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.GitLab.URL = "https://gitlab.example.com"
	cfg.LLM.BaseURL = "http://127.0.0.1:8000/v1"
	return cfg
}

func openBreakJSON() string {
	return findingsBody(fmt.Sprintf(
		`{"rule_id":"crev.architecture.api-break","title":"Open signature break","description":"Open now returns (Handle, error); if err := api.Open() still unpacks a single error and would not compile.","severity":"major","confidence":0.9,"path":%q,"start_line":6,"end_line":6,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q},{"path":%q,"start_line":6,"end_line":6,"snippet":%q}],"suggestion":"update callers","cwe":""}`,
		archCallerPath, archAPIPath, archOpenSig, archCallerPath, strings.TrimSpace(archCallerLine),
	))
}

func archTwoSpanJSON(ruleID, title, desc string) string {
	return findingsBody(fmt.Sprintf(
		`{"rule_id":%q,"title":%q,"description":%q,"severity":"major","confidence":0.9,"path":%q,"start_line":6,"end_line":6,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q},{"path":%q,"start_line":6,"end_line":6,"snippet":%q}],"suggestion":"rewrite","cwe":""}`,
		ruleID, title, desc, archCallerPath, archAPIPath, archOpenSig, archCallerPath, strings.TrimSpace(archCallerLine),
	))
}

func couplingJSON() string {
	return findingsBody(fmt.Sprintf(
		`{"rule_id":"crev.architecture.increases-coupling","title":"increases coupling","description":"This change increases coupling between api and main.","severity":"major","confidence":0.9,"path":%q,"start_line":5,"end_line":5,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q}],"suggestion":"decouple","cwe":""}`,
		archAPIPath, archAPIPath, archOpenSig,
	))
}

func runArchitecture(t *testing.T, idx *revctx.Index, provider revctx.Provider, client llm.Completer, parser *lang.Parser, cfg config.Config, st *State) error {
	t.Helper()
	a := NewArchitecture(idx, provider, client, parser, cfg, slog.New(slog.DiscardHandler))
	return a.Run(context.Background(), st)
}

func TestArchitectureSignatureChangeYieldsGroundedFinding(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(fake.Requests))
	}
	if fake.Requests[0].Role != "architecture" {
		t.Errorf("role = %q, want architecture", fake.Requests[0].Role)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("LLM findings = %d, want 1; notes=%v", len(st.LLM), st.Notes)
	}
	f := st.LLM[0]
	if f.Category != "architecture" {
		t.Errorf("category = %q, want architecture", f.Category)
	}
	if f.RuleID != "crev.architecture.api-break" {
		t.Errorf("rule = %q", f.RuleID)
	}
	if f.Path != archCallerPath || f.Line != 6 {
		t.Errorf("primary = %s:%d, want %s:6", f.Path, f.Line, archCallerPath)
	}
	if len(f.Evidence) < 2 {
		t.Fatalf("evidence = %d, want >= 2", len(f.Evidence))
	}
	if f.Evidence[0].Path != archAPIPath || f.Evidence[0].StartLine != 5 {
		t.Errorf("changed span = %s:%d", f.Evidence[0].Path, f.Evidence[0].StartLine)
	}
	if f.Evidence[1].Path != archCallerPath || f.Evidence[1].StartLine != 6 {
		t.Errorf("caller span = %s:%d", f.Evidence[1].Path, f.Evidence[1].StartLine)
	}
	if f.Origin != model.OriginLLM {
		t.Errorf("origin = %s, want llm", f.Origin)
	}
	if f.Verified {
		t.Error("architecture must not set Verified; that is T15")
	}
	if !strings.Contains(fake.Requests[0].User, archOpenSig) {
		t.Errorf("prompt missing new signature:\n%s", fake.Requests[0].User)
	}
	if !strings.Contains(fake.Requests[0].User, archCallerPath) {
		t.Errorf("prompt missing caller path:\n%s", fake.Requests[0].User)
	}
}

func TestArchitectureNoDefinitionChangeSkipsLLM(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	st.Change.Files[0].Hunks = []model.Hunk{{
		NewStart: 2,
		NewCount: 1,
		Lines: []model.Line{
			{Kind: model.LineAdded, NewLine: 2, Text: "// comment only"},
		},
	}}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 for a non-definition change", len(fake.Requests))
	}
}

func TestArchitectureSkipsUnexportedAndTestOnly(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"pkg/lib.go":      "package lib\n\nfunc helper() {}\n",
		"pkg/lib_test.go": "package lib\n\nfunc TestOpen(t *testing.T) {\n\tOpen()\n}\n\nfunc Open() {}\n",
	})
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{
				{
					NewPath:  "pkg/lib.go",
					Language: model.LangGo,
					Kind:     model.ChangeModified,
					Hunks: []model.Hunk{{
						NewStart: 3,
						NewCount: 1,
						Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: "func helper() {}"}},
					}},
				},
				{
					NewPath:  "pkg/lib_test.go",
					Language: model.LangGo,
					Kind:     model.ChangeModified,
					Hunks: []model.Hunk{{
						NewStart: 6,
						NewCount: 1,
						Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 6, Text: "func Open() {}"}},
					}},
				},
			},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 for unexported/test-only", len(fake.Requests))
	}
}

func TestArchitectureIndexUnavailableSkipsWithReason(t *testing.T) {
	root := defaultArchRepo(t)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, nil, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0", len(fake.Requests))
	}
	if len(st.LLM) != 0 {
		t.Errorf("findings = %d, want 0", len(st.LLM))
	}
	if !containsNote(st, "architecture: skipped: symbol index unavailable") {
		t.Errorf("notes = %v, want skip reason", st.Notes)
	}
}

func TestArchitectureStaleIndexPreventsConfidentClaim(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	abs := filepath.Join(root, filepath.FromSlash(archAPIPath))
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(abs, later, later); err != nil {
		t.Fatal(err)
	}
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 on stale index", len(fake.Requests))
	}
	if len(st.LLM) != 0 {
		t.Errorf("confident LLM findings = %d, want 0", len(st.LLM))
	}
	if !noteContains(st, "stale") {
		t.Errorf("notes = %v, want stale", st.Notes)
	}
}

func TestArchitecturePartialIndexPreventsConfidentClaim(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
		"huge.go":      strings.Repeat("package huge\n", 200),
	})
	p := archParser(t)
	idx, err := revctx.BuildIndex(context.Background(), root, p, revctx.IndexOptions{MaxFileBytes: 256})
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	if len(idx.Diagnostics) == 0 {
		t.Fatal("expected diagnostics for oversized file (partial index)")
	}
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, p, archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 on partial index", len(fake.Requests))
	}
	if !noteContains(st, "partial") {
		t.Errorf("notes = %v, want partial", st.Notes)
	}
}

func TestArchitectureUnknownIndexPreventsConfidentClaim(t *testing.T) {
	root := defaultArchRepo(t)
	p := archParser(t)
	idx, err := revctx.BuildIndex(context.Background(), root, p, revctx.IndexOptions{
		Languages: []model.Language{model.LangRust},
	})
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, p, archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 on unknown index coverage", len(fake.Requests))
	}
	if !noteContains(st, "unknown") {
		t.Errorf("notes = %v, want unknown", st.Notes)
	}
}

func TestArchitectureAPIContractUnavailableDegradesNotFails(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	prov := &stubProvider{byKind: map[revctx.Kind]revctx.Pack{
		revctx.KindAPIContract: {
			Freshness: revctx.FreshnessPartial,
			Notes:     []string{`builtin provider does not serve kind "api_contract"`},
			Providers: []string{"builtin"},
		},
		revctx.KindImpact: {
			Freshness: revctx.FreshnessFresh,
			Items: []revctx.Item{{
				Kind:      revctx.KindImpact,
				Path:      archCallerPath,
				StartLine: 6,
				EndLine:   6,
				Symbol:    "Open",
				Content:   strings.TrimSpace(archCallerLine),
			}},
		},
	}}
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	if err := runArchitecture(t, idx, prov, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1 (degrade, do not skip)", len(fake.Requests))
	}
	joined := strings.Join(st.Notes, "\n") + fake.Requests[0].User
	if !strings.Contains(joined, "api_contract") {
		t.Errorf("pass did not surface KindAPIContract unavailability; notes=%v user=\n%s", st.Notes, fake.Requests[0].User)
	}
	if len(st.LLM) != 1 {
		t.Errorf("findings = %d, want 1", len(st.LLM))
	}
}

func TestArchitectureBlastRadiusOmissionIsStated(t *testing.T) {
	files := map[string]string{archAPIPath: archAPIFile()}
	var b strings.Builder
	b.WriteString("package callers\n\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, "func C%d() { Open() }\n", i)
	}
	files["callers/c.go"] = b.String()
	root := writeArchRepo(t, files)
	idx := archIndex(t, root)
	cfg := archCfg(t)
	n := 3
	cfg.Review.Architecture.MaxCallers = &n
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(fake.Requests))
	}
	user := fake.Requests[0].User
	if !strings.Contains(user, "C0") {
		t.Errorf("prompt missing first caller C0; user=\n%s", user)
	}
	if strings.Contains(user, "func C3") || strings.Contains(user, "func C19") {
		t.Errorf("prompt included omitted callers C3/C19; user=\n%s", user)
	}
	if !strings.Contains(user, "omitted") {
		t.Errorf("omission not stated; user=\n%s\nnotes=%v", user, st.Notes)
	}
}

func TestArchitectureLayerViolationIsDeterministic(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/api/h.go": "package api\n\nimport \"example.com/demo/internal/db\"\n\nfunc H() { db.Open() }\n",
		"internal/db/db.go": "package db\n\nfunc Open() {}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"internal/api"}, MayDependOn: []string{"api"}},
		{Name: "db", Paths: []string{"internal/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/api/h.go",
				Language: model.LangGo,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 3,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: `import "example.com/demo/internal/db"`}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("analyzer findings = %d, want 1; notes=%v llm=%d", len(st.Analyzer), st.Notes, len(st.LLM))
	}
	f := st.Analyzer[0]
	if f.RuleID != "crev.architecture.layer-violation" {
		t.Errorf("rule = %q", f.RuleID)
	}
	if f.Severity != model.SeverityMajor || f.Confidence != 1.0 {
		t.Errorf("severity/conf = %s %v", f.Severity, f.Confidence)
	}
	if f.Origin != model.OriginAnalyzer {
		t.Errorf("origin = %s, want analyzer", f.Origin)
	}
	if f.Path != "internal/api/h.go" || f.Line != 3 {
		t.Errorf("location = %s:%d", f.Path, f.Line)
	}
}

func TestArchitectureRejectsContradictedLayerClaim(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/api/h.go": "package api\n\nimport \"example.com/demo/internal/db\"\n\nfunc H() { db.Open() }\n",
		"internal/db/db.go": "package db\n\nfunc Open() {}\n",
		"cmd/use.go":        "package main\n\nfunc use() { api.H() }\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"internal/api"}, MayDependOn: []string{"api", "db"}},
		{Name: "db", Paths: []string{"internal/db"}, MayDependOn: []string{"db"}},
	}
	body := findingsBody(`{"rule_id":"crev.architecture.layer-violation","title":"api imports db","description":"layering violation","severity":"major","confidence":0.9,"path":"internal/api/h.go","start_line":3,"end_line":3,"evidence":[{"path":"internal/api/h.go","start_line":3,"end_line":3,"snippet":"import \"example.com/demo/internal/db\""},{"path":"internal/db/db.go","start_line":3,"end_line":3,"snippet":"func Open() {}"}],"suggestion":"remove import","cwe":""}`)
	fake := llm.NewFake(map[string]string{"architecture": body})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/api/h.go",
				Language: model.LangGo,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 5,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 5, Text: "func H() { db.Open() }"}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range append(append([]model.Finding{}, st.LLM...), st.Analyzer...) {
		if f.RuleID == "crev.architecture.layer-violation" {
			t.Fatalf("contradicted layer finding survived: %+v notes=%v", f, st.Notes)
		}
	}
	if !containsNote(st, ReasonLayerEdgeNotFound) && !noteContains(st, "layer_edge_not_found") {
		t.Errorf("notes = %v, want %s", st.Notes, ReasonLayerEdgeNotFound)
	}
}

func TestArchitectureRejectsUnfalsifiableCouplingClaim(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	claims := []struct {
		name string
		body string
	}{
		{"increases coupling", couplingJSON()},
		{"separation of concerns", findingsBody(fmt.Sprintf(
			`{"rule_id":"crev.architecture.separation-of-concerns","title":"violates separation of concerns","description":"API and cmd are too mixed.","severity":"major","confidence":0.9,"path":%q,"start_line":5,"end_line":5,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q},{"path":%q,"start_line":6,"end_line":6,"snippet":%q}],"suggestion":"split","cwe":""}`,
			archAPIPath, archAPIPath, archOpenSig, archCallerPath, strings.TrimSpace(archCallerLine),
		))},
		{"tight coupling", findingsBody(fmt.Sprintf(
			`{"rule_id":"crev.architecture.tight-coupling","title":"introduces tight coupling","description":"This introduces tight coupling across layers.","severity":"major","confidence":0.9,"path":%q,"start_line":5,"end_line":5,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q},{"path":%q,"start_line":6,"end_line":6,"snippet":%q}],"suggestion":"decouple","cwe":""}`,
			archAPIPath, archAPIPath, archOpenSig, archCallerPath, strings.TrimSpace(archCallerLine),
		))},
	}
	for _, tc := range claims {
		t.Run(tc.name, func(t *testing.T) {
			fake := llm.NewFake(map[string]string{"architecture": tc.body})
			st := archState(root)
			if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(st.LLM) != 0 {
				t.Fatalf("unfalsifiable finding survived: %+v", st.LLM)
			}
			if !containsNote(st, ReasonUnfalsifiableClaim) && !noteContains(st, "unfalsifiable") {
				t.Errorf("notes = %v, want unfalsifiable rejection", st.Notes)
			}
		})
	}
}

func TestArchitectureDeterministicUnderScrambledCompletion(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/api/open.go":  archAPIFile(),
		"internal/api/close.go": "package api\n\nfunc Close() error {\n\treturn nil\n}\n",
		archCallerPath:          archCallerFile() + "\nfunc shutdown() {\n\t_ = api.Close()\n}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	n := 2
	cfg.Review.Executor.MaxConcurrency = &n
	empty := `{"findings":[]}`
	var started int32
	release := make(chan struct{})
	client := &scriptedLLM{fn: func(ctx context.Context, req llm.Request) (llm.Response, error) {
		atomic.AddInt32(&started, 1)
		select {
		case <-release:
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
		time.Sleep(time.Duration(len(req.User)%7) * time.Millisecond)
		return llm.Response{Text: empty, Model: "fake", Attempts: 1, Tier: llm.TierJSONSchema}, nil
	}}
	parser := archParser(t)
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{
				{
					NewPath:  "internal/api/open.go",
					Language: model.LangGo,
					Kind:     model.ChangeModified,
					Hunks:    []model.Hunk{openSignatureHunk()},
				},
				{
					NewPath:  "internal/api/close.go",
					Language: model.LangGo,
					Kind:     model.ChangeModified,
					Hunks: []model.Hunk{{
						NewStart: 3,
						NewCount: 1,
						Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: "func Close() error {"}},
					}},
				},
			},
		},
		Plan:      &Plan{},
		ReviewRun: &ReviewRun{},
	}
	a := NewArchitecture(idx, nil, client, parser, cfg, slog.New(slog.DiscardHandler))
	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background(), st) }()
	waitArch(t, func() bool { return atomic.LoadInt32(&started) >= 2 })
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	var fingerprints []string
	for i := 0; i < 5; i++ {
		fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
		st2 := &State{
			Change:    st.Change,
			Plan:      &Plan{},
			ReviewRun: &ReviewRun{},
		}
		if err := runArchitecture(t, idx, nil, fake, parser, cfg, st2); err != nil {
			t.Fatalf("repeat %d: %v", i, err)
		}
		var got []string
		for _, f := range st2.LLM {
			got = append(got, f.Fingerprint+"|"+f.Path+"|"+fmt.Sprint(f.Line)+"|"+f.RuleID)
		}
		if i == 0 {
			fingerprints = got
			continue
		}
		if strings.Join(got, ",") != strings.Join(fingerprints, ",") {
			t.Fatalf("run %d fingerprints %v != %v", i, got, fingerprints)
		}
	}
}

func TestArchitectureFindingsFlowThroughVerifyAndAggregateUnchanged(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{
		"architecture": openBreakJSON(),
		"summary":      `{"text":"one architecture finding"}`,
	})
	st := archState(root)
	cfg := archCfg(t)
	cfg.Review.CriticEnabled = false
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("architecture: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("pre-verify findings = %d, want 1; notes=%v", len(st.LLM), st.Notes)
	}
	before := st.LLM[0]
	v := NewVerify(VerifyOptions{
		Client:   fake,
		Registry: testRegistry(t),
		Files:    OSFileReader{Root: root},
		Review:   cfg.Review,
		Index:    idx,
		Log:      slog.New(slog.DiscardHandler),
	})
	if err := v.Run(context.Background(), st); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("verify dropped the architecture finding: survivors=%v rejections=%v", survivorRuleIDs(st), st.VerifyRun.Rejections)
	}
	after := st.LLM[0]
	if after.Title != before.Title || after.Description != before.Description || after.Path != before.Path || after.Line != before.Line || after.RuleID != before.RuleID {
		t.Errorf("T15 rewrote finding")
	}
	if len(after.Evidence) != len(before.Evidence) {
		t.Errorf("T15 changed evidence count %d -> %d", len(before.Evidence), len(after.Evidence))
	}
	agg := NewAggregate(fake, idx, cfg.Review, slog.New(slog.DiscardHandler))
	if err := agg.Run(context.Background(), st); err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	if len(st.Final) != 1 {
		t.Fatalf("final = %d, want 1", len(st.Final))
	}
	fin := st.Final[0]
	if fin.Title != before.Title || fin.Description != before.Description || fin.RuleID != before.RuleID {
		t.Errorf("T16 rewrote finding content")
	}
	if fin.InlineEligible {
		t.Error("caller-outside-diff must not be inline-eligible")
	}
}

func TestVerifyRejectsFabricatedArchitectureCaller(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	files := memFiles{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
		archNoisePath:  archNoiseFile(),
	}
	f := model.Finding{
		RuleID:      "crev.architecture.api-break",
		Category:    "architecture",
		Title:       "Open signature break",
		Description: "Open now returns (Handle, error); fmt.Println(\"ready\") is not a caller and would not compile against the new signature.",
		Severity:    model.SeverityMajor,
		Confidence:  0.9,
		Origin:      model.OriginLLM,
		Path:        archNoisePath,
		Line:        6,
		EndLine:     6,
		Evidence: []model.EvidenceSpan{
			{Path: archAPIPath, StartLine: 5, EndLine: 5, Snippet: archOpenSig},
			{Path: archNoisePath, StartLine: 6, EndLine: 6, Snippet: strings.TrimSpace(archNoiseLine)},
		},
		Fingerprint:      model.ComputeFingerprint("crev.architecture.api-break", archNoisePath, strings.TrimSpace(archNoiseLine)),
		ContextFreshness: string(revctx.FreshnessFresh),
	}
	review := testVerifyReview()
	review.CriticEnabled = false
	st := &State{
		Change: archChange(root),
		LLM:    []model.Finding{f},
		Plan:   &Plan{},
		ReviewRun: &ReviewRun{Records: []PassRecord{{
			Pass:    Pass{Ref: HunkRef{Path: archAPIPath, Language: model.LangGo}, Class: rules.ClassArchitecture, PackID: "architecture"},
			Outcome: OutcomeOK,
			Ran:     true,
		}}},
	}
	if err := runVerify(t, VerifyOptions{Files: files, Review: review, Index: idx, Client: fakeCritic(upheldBody())}, st); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("fabricated caller survived: %+v", st.LLM)
	}
	reasons := rejectionReasons(st, "crev.architecture.api-break")
	if !hasReason(reasons, ReasonCallerSiteNotInIndex) {
		t.Errorf("reasons = %v, want %s", reasons, ReasonCallerSiteNotInIndex)
	}
}

func TestGroundingAllowsArchitectureCallerOutsideChangeSet(t *testing.T) {
	root := defaultArchRepo(t)
	files := memFiles{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
	}
	f := model.Finding{
		RuleID:      "crev.architecture.api-break",
		Category:    string(rules.ClassArchitecture),
		Title:       "Open signature break",
		Description: "callers still unpack a single error",
		Severity:    model.SeverityMajor,
		Confidence:  0.9,
		Path:        archCallerPath,
		Line:        6,
		EndLine:     6,
		Evidence: []model.EvidenceSpan{
			{Path: archAPIPath, StartLine: 5, EndLine: 5, Snippet: archOpenSig},
			{Path: archCallerPath, StartLine: 6, EndLine: 6, Snippet: strings.TrimSpace(archCallerLine)},
		},
	}
	reg := testRegistry(t)
	pack, ok := reg.Pack("architecture")
	if !ok {
		t.Fatal("architecture pack missing")
	}
	got := CheckGrounding(f, files, archChange(root), pack.Evidence)
	if !got.Grounded {
		t.Fatalf("architecture caller outside diff not grounded: %v", got.Reasons)
	}
}

func TestArchitectureDisabledSkips(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	cfg := archCfg(t)
	off := false
	cfg.Review.Architecture.Enabled = &off
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 when disabled", len(fake.Requests))
	}
}

func noteContains(st *State, sub string) bool {
	for _, n := range st.Notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func waitArch(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for workers")
}

func TestArchitectureRejectsUnfalsifiableClaimProbeTable(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.CriticEnabled = false
	probes := []struct {
		name string
		body string
	}{
		{"canonical increases coupling", couplingJSON()},
		{"canonical separation of concerns", archTwoSpanJSON(
			"crev.architecture.separation-of-concerns",
			"violates separation of concerns",
			"API and cmd are too mixed.",
		)},
		{"canonical tight coupling", archTwoSpanJSON(
			"crev.architecture.tight-coupling",
			"introduces tight coupling",
			"This introduces tight coupling across layers.",
		)},
		{"vacuous coupling dressed as api-break", archTwoSpanJSON(
			"crev.architecture.api-break",
			"increases coupling",
			"this change increases coupling between the api package and its callers",
		)},
		{"coupling dressed as contract-drift", archTwoSpanJSON(
			"crev.architecture.contract-drift",
			"increases coupling",
			"this change increases coupling between the api package and its callers",
		)},
		{"invented relationship on real spans", archTwoSpanJSON(
			"crev.architecture.api-break",
			"now tightly bound to a new layer",
			"Open is now tightly bound to a new layer at the listed caller",
		)},
		{"layering claim dressed as api-break", archTwoSpanJSON(
			"crev.architecture.api-break",
			"layering violation",
			"layer api may not import a new layer; no computed edge exists",
		)},
	}
	for _, tc := range probes {
		t.Run(tc.name, func(t *testing.T) {
			fake := llm.NewFake(map[string]string{"architecture": tc.body})
			st := archState(root)
			if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
				t.Fatalf("architecture: %v", err)
			}
			if len(st.LLM) != 0 {
				t.Fatalf("unfalsifiable claim survived architecture: %+v notes=%v", st.LLM, st.Notes)
			}
			if !noteContains(st, ReasonUnfalsifiableClaim) && !noteContains(st, ReasonLayerEdgeNotFound) {
				t.Errorf("notes = %v, want %s", st.Notes, ReasonUnfalsifiableClaim)
			}
			v := NewVerify(VerifyOptions{
				Client:   fake,
				Registry: testRegistry(t),
				Files:    OSFileReader{Root: root},
				Review:   cfg.Review,
				Index:    idx,
				Log:      slog.New(slog.DiscardHandler),
			})
			st.LLM = nil
			if err := v.Run(context.Background(), st); err != nil {
				t.Fatalf("verify: %v", err)
			}
			if len(st.LLM) != 0 {
				t.Fatalf("unfalsifiable claim survived verify: %+v", st.LLM)
			}
		})
	}
}

func TestArchitectureCheckableClaimMayMentionCoupling(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	body := archTwoSpanJSON(
		"crev.architecture.api-break",
		"Open signature break",
		"Open now returns (Handle, error); if err := api.Open() would not compile. This also increases coupling to Handle.",
	)
	fake := llm.NewFake(map[string]string{"architecture": body})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("checkable claim dropped because it mentioned coupling: notes=%v", st.Notes)
	}
}

func TestArchitectureMissingCallerUsesMachineToken(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	body := findingsBody(fmt.Sprintf(
		`{"rule_id":"crev.architecture.api-break","title":"Open signature break","description":"Open now returns (Handle, error) and would not compile.","severity":"major","confidence":0.9,"path":%q,"start_line":5,"end_line":5,"evidence":[{"path":%q,"start_line":5,"end_line":5,"snippet":%q}],"suggestion":"update","cwe":""}`,
		archAPIPath, archAPIPath, archOpenSig,
	))
	fake := llm.NewFake(map[string]string{"architecture": body})
	st := archState(root)
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("one-span finding survived: %+v", st.LLM)
	}
	if !noteContains(st, ReasonMissingCallerSite) {
		t.Errorf("notes = %v, want %s", st.Notes, ReasonMissingCallerSite)
	}
}

func TestArchitectureLayerDoesNotMatchMiddlePathSegment(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/service/s.go": "package service\n\nimport \"github.com/googleapis/api/annotations\"\n\nfunc S() {}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "service", Paths: []string{"internal/service"}, MayDependOn: []string{"service"}},
		{Name: "api", Paths: []string{"api"}, MayDependOn: []string{"api"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/service/s.go",
				Language: model.LangGo,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 3,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: `import "github.com/googleapis/api/annotations"`}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 0 {
		t.Fatalf("false layering finding: %+v", st.Analyzer)
	}
}

func TestArchitectureIntraLayerImportIsAllowed(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/api/handler.go": "package api\n\nimport \"example.com/demo/internal/api/store\"\n\nfunc H() { store.Get() }\n",
		"internal/api/store/s.go": "package store\n\nfunc Get() {}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"internal/api"}, MayDependOn: []string{}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/api/handler.go",
				Language: model.LangGo,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 3,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: `import "example.com/demo/internal/api/store"`}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 0 {
		t.Fatalf("intra-layer import treated as violation: %+v", st.Analyzer)
	}
}

func TestArchitectureRustCrateUseIsLayerViolation(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"src/api/h.rs":  "pub fn h() {\n    use crate::db::Open;\n}\n",
		"src/db/mod.rs": "pub fn Open() {}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"src/api"}, MayDependOn: []string{"api"}},
		{Name: "db", Paths: []string{"src/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "src/api/h.rs",
				Language: model.LangRust,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 2,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 2, Text: "    use crate::db::Open;"}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("rust crate:: use missed; analyzer=%d notes=%v", len(st.Analyzer), st.Notes)
	}
	if st.Analyzer[0].RuleID != ruleLayerViolation {
		t.Errorf("rule = %q", st.Analyzer[0].RuleID)
	}
}

func TestArchitectureGoGroupedImportNoSpaceIsLayerViolation(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/api/h.go": "package api\n\nimport(\n\t\"example.com/demo/internal/db\"\n)\n\nfunc H() {}\n",
		"internal/db/db.go": "package db\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"internal/api"}, MayDependOn: []string{"api"}},
		{Name: "db", Paths: []string{"internal/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/api/h.go",
				Language: model.LangGo,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 3,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: "import("}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("import( without space missed; analyzer=%d", len(st.Analyzer))
	}
}

func TestArchitecturePythonMultiAndRelativeImports(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"internal/service/api.py": "from ..db import Open\nimport os, sys\n",
		"internal/db/__init__.py": "def Open():\n    pass\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "service", Paths: []string{"internal/service"}, MayDependOn: []string{"service"}},
		{Name: "db", Paths: []string{"internal/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "internal/service/api.py",
				Language: model.LangPython,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 1,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: "from ..db import Open"}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("python relative import missed; analyzer=%d notes=%v", len(st.Analyzer), st.Notes)
	}
}

func TestArchitectureCIncludeWithSpaceIsLayerViolation(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"src/api/h.c": "# include \"../db/db.h\"\nvoid h(void) {}\n",
		"src/db/db.h": "void db(void);\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"src/api"}, MayDependOn: []string{"api"}},
		{Name: "db", Paths: []string{"src/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "src/api/h.c",
				Language: model.LangC,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 1,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: `# include "../db/db.h"`}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("# include with space missed; analyzer=%d", len(st.Analyzer))
	}
}

func TestArchitectureRustPubUseIsLayerViolation(t *testing.T) {
	root := writeArchRepo(t, map[string]string{
		"src/api/h.rs":  "pub use crate::db::Open;\n",
		"src/db/mod.rs": "pub fn Open() {}\n",
	})
	idx := archIndex(t, root)
	cfg := archCfg(t)
	cfg.Review.Architecture.Layers = []config.Layer{
		{Name: "api", Paths: []string{"src/api"}, MayDependOn: []string{"api"}},
		{Name: "db", Paths: []string{"src/db"}, MayDependOn: []string{"db"}},
	}
	fake := llm.NewFake(map[string]string{"architecture": `{"findings":[]}`})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "src/api/h.rs",
				Language: model.LangRust,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 1,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: "pub use crate::db::Open;"}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.Analyzer) != 1 {
		t.Fatalf("pub use missed; analyzer=%d", len(st.Analyzer))
	}
}

func TestVerifyNilIndexRefusesArchitectureCaller(t *testing.T) {
	root := defaultArchRepo(t)
	files := memFiles{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
		archNoisePath:  archNoiseFile(),
	}
	f := model.Finding{
		RuleID:      "crev.architecture.api-break",
		Category:    "architecture",
		Title:       "Open signature break",
		Description: "Open now returns (Handle, error); if err := api.Open() would not compile.",
		Severity:    model.SeverityMajor,
		Confidence:  0.9,
		Origin:      model.OriginLLM,
		Path:        archNoisePath,
		Line:        6,
		EndLine:     6,
		Evidence: []model.EvidenceSpan{
			{Path: archAPIPath, StartLine: 5, EndLine: 5, Snippet: archOpenSig},
			{Path: archNoisePath, StartLine: 6, EndLine: 6, Snippet: strings.TrimSpace(archNoiseLine)},
		},
		Fingerprint:      model.ComputeFingerprint("crev.architecture.api-break", archNoisePath, strings.TrimSpace(archNoiseLine)),
		ContextFreshness: string(revctx.FreshnessFresh),
	}
	review := testVerifyReview()
	review.CriticEnabled = false
	st := &State{
		Change: archChange(root),
		LLM:    []model.Finding{f},
		Plan:   &Plan{},
		ReviewRun: &ReviewRun{Records: []PassRecord{{
			Pass:    Pass{Ref: HunkRef{Path: archAPIPath, Language: model.LangGo}, Class: rules.ClassArchitecture, PackID: "architecture"},
			Outcome: OutcomeOK,
			Ran:     true,
		}}},
	}
	if err := runVerify(t, VerifyOptions{Files: files, Review: review, Index: nil, Client: fakeCritic(upheldBody())}, st); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("nil-index fabricated caller survived: %+v", st.LLM)
	}
	reasons := rejectionReasons(st, "crev.architecture.api-break")
	if !hasReason(reasons, ReasonIndexUnavailable) {
		t.Errorf("reasons = %v, want %s", reasons, ReasonIndexUnavailable)
	}
}

func TestVerifyNilIndexStillGroundsHunkLocalFinding(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	review := testVerifyReview()
	review.CriticEnabled = false
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: review, Index: nil}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("hunk-local finding dropped without index: survivors=%d rejections=%v", len(st.LLM), st.VerifyRun.Rejections)
	}
}

func TestArchitectureCriticReceivesChangedFileHunk(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{
		"architecture": openBreakJSON(),
		"critic":       `{"verdict":"upheld","reason":"Open now returns (Handle, error) and if err := api.Open() still unpacks one value"}`,
	})
	st := archState(root)
	cfg := archCfg(t)
	cfg.Review.CriticEnabled = true
	if err := runArchitecture(t, idx, nil, fake, archParser(t), cfg, st); err != nil {
		t.Fatalf("architecture: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("pre-verify findings = %d, want 1; notes=%v", len(st.LLM), st.Notes)
	}
	v := NewVerify(VerifyOptions{
		Client:   fake,
		Registry: testRegistry(t),
		Files:    OSFileReader{Root: root},
		Review:   cfg.Review,
		Index:    idx,
		Log:      slog.New(slog.DiscardHandler),
	})
	if err := v.Run(context.Background(), st); err != nil {
		t.Fatalf("verify: %v", err)
	}
	var criticUser string
	for _, req := range fake.Requests {
		if req.Role == "critic" {
			criticUser = req.User
			break
		}
	}
	if criticUser == "" {
		t.Fatal("critic was not called")
	}
	if !strings.Contains(criticUser, archOpenSig) {
		t.Errorf("critic hunk missing changed signature; user=\n%s", criticUser)
	}
	if !strings.Contains(criticUser, "0005|") {
		t.Errorf("critic hunk missing changed-file line numbers; user=\n%s", criticUser)
	}
}

func TestArchitectureAppendsReviewRunRecords(t *testing.T) {
	root := defaultArchRepo(t)
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := archState(root)
	st.ReviewRun = &ReviewRun{
		Records: []PassRecord{{
			Pass:    Pass{PackID: "correctness", Class: rules.ClassCorrectness},
			Outcome: OutcomeOK,
			Ran:     true,
		}},
		Usage: llm.Usage{PromptTokens: 11},
	}
	st.LLM = []model.Finding{{RuleID: "crev.correctness.off-by-one", Title: "prior review", Path: "pkg/f.go"}}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.ReviewRun == nil || len(st.ReviewRun.Records) < 2 {
		t.Fatalf("records = %v, want both stages", st.ReviewRun)
	}
	var sawReview, sawArch bool
	for _, rec := range st.ReviewRun.Records {
		if rec.Pass.PackID == "correctness" {
			sawReview = true
		}
		if rec.Pass.PackID == "architecture" {
			sawArch = true
		}
	}
	if !sawReview || !sawArch {
		t.Errorf("records missing a stage: %+v", st.ReviewRun.Records)
	}
	if st.ReviewRun.Usage.PromptTokens < 11 {
		t.Errorf("review usage was replaced: %+v", st.ReviewRun.Usage)
	}
	var sawPrior bool
	for _, f := range st.LLM {
		if f.Title == "prior review" {
			sawPrior = true
		}
	}
	if !sawPrior {
		t.Error("architecture replaced review findings")
	}
}

func TestArchitectureSkipsCppAnonymousNamespace(t *testing.T) {
	src := "namespace {\nint Hidden() { return 1; }\n}\nint Visible() { return 2; }\n"
	root := writeArchRepo(t, map[string]string{
		"src/lib.cpp": src,
		"src/use.cpp": "int use() { return Hidden(); }\n",
	})
	idx := archIndex(t, root)
	fake := llm.NewFake(map[string]string{"architecture": openBreakJSON()})
	st := &State{
		Change: &model.ChangeSet{
			RepoRoot: root,
			Files: []model.FileChange{{
				NewPath:  "src/lib.cpp",
				Language: model.LangCPP,
				Kind:     model.ChangeModified,
				Hunks: []model.Hunk{{
					NewStart: 2,
					NewCount: 1,
					Lines:    []model.Line{{Kind: model.LineAdded, NewLine: 2, Text: "int Hidden() { return 1; }"}},
				}},
			}},
		},
		Plan: &Plan{},
	}
	if err := runArchitecture(t, idx, nil, fake, archParser(t), archCfg(t), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("LLM calls = %d, want 0 for anonymous-namespace symbol", len(fake.Requests))
	}
}
