package rules

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/model"
)

func sampleInput(lang model.Language) Input {
	return Input{
		Language:  lang,
		Path:      "pkg/f.go",
		Hunk:      "0012| for i := 0; i <= len(xs); i++ {\n0013| \txs[i] = 0\n",
		Enclosing: "func Wipe(xs []int) {\n\tfor i := 0; i <= len(xs); i++ {\n\t\txs[i] = 0\n\t}\n}\n",
		Context: revctx.Pack{
			Freshness: revctx.FreshnessFresh,
			Items: []revctx.Item{
				{
					Provider:  "treesitter",
					Kind:      revctx.KindCallers,
					Path:      "pkg/g.go",
					StartLine: 4,
					EndLine:   8,
					Symbol:    "Wipe",
					Content:   "func Caller() { Wipe(nil) }",
				},
			},
			Notes: []string{"note-b", "note-a"},
		},
		BudgetTokens: 2000,
		KnownFindings: []model.Finding{
			{RuleID: "SA4006", Path: "pkg/f.go", Line: 10, Title: "this value of x is never used", Severity: model.SeverityMinor},
		},
		MRTitle: "fix wipe",
	}
}

func TestRenderIsByteIdenticalAcrossRepeatsAndMapOrder(t *testing.T) {
	reg := mustLoad(t)
	p, ok := reg.Lookup(ClassConcurrency, model.LangGo)
	if !ok {
		t.Fatal("missing concurrency.go")
	}
	inA := sampleInput(model.LangGo)
	inA.Extra = map[string]string{"zeta": "Z", "alpha": "A", "mu": "M"}
	inB := sampleInput(model.LangGo)
	inB.Extra = map[string]string{"mu": "M", "alpha": "A", "zeta": "Z"}

	first, err := p.Render(inA)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for i := 0; i < 20; i++ {
		got, err := p.Render(inA)
		if err != nil {
			t.Fatalf("Render repeat: %v", err)
		}
		if got.System != first.System || got.User != first.User {
			t.Fatalf("repeat %d produced a different prompt", i)
		}
	}
	gotB, err := p.Render(inB)
	if err != nil {
		t.Fatalf("Render B: %v", err)
	}
	if gotB.System != first.System || gotB.User != first.User {
		t.Fatal("map insertion order leaked into the prompt")
	}
}

func TestRenderDoesNotHTMLEscapeCode(t *testing.T) {
	reg := mustLoad(t)
	p, _ := reg.Lookup(ClassCorrectness, model.LangGo)
	in := sampleInput(model.LangGo)
	in.Hunk = "0001| if a < b && c > d {\n0002| \t#include <stdio.h>\n"
	got, err := p.Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(got.User, "&lt;") || strings.Contains(got.System, "&lt;") {
		t.Fatal("prompt HTML-escaped <")
	}
	if strings.Contains(got.User, "&amp;") {
		t.Fatal("prompt HTML-escaped &")
	}
	if !strings.Contains(got.User, "a < b && c > d") {
		t.Errorf("user prompt missing raw comparison: %s", got.User)
	}
	if !strings.Contains(got.User, "#include <stdio.h>") {
		t.Errorf("user prompt missing raw include: %s", got.User)
	}
}

func TestRenderMarksBudgetTruncationAndDroppedItems(t *testing.T) {
	reg := mustLoad(t)
	p, _ := reg.Lookup(ClassCorrectness, model.LangGo)
	in := sampleInput(model.LangGo)
	in.Enclosing = "func Big() {\n" + strings.Repeat("\tline()\n", 80) + "}\n"
	in.Context.Items = []revctx.Item{
		{Kind: revctx.KindDefinitions, Path: "a.go", StartLine: 1, EndLine: 2, Symbol: "A", Content: strings.Repeat("AAAA", 40)},
		{Kind: revctx.KindCallers, Path: "b.go", StartLine: 1, EndLine: 2, Symbol: "B", Content: strings.Repeat("BBBB", 40)},
		{Kind: revctx.KindImpact, Path: "c.go", StartLine: 1, EndLine: 2, Symbol: "C", Content: strings.Repeat("CCCC", 40)},
	}
	in.BudgetTokens = 30
	got, err := p.Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got.User, "... truncated") {
		t.Fatalf("budget-limited prompt missing truncation marker:\n%s", got.User)
	}
	if !strings.Contains(got.User, "omitted") {
		t.Fatalf("budget-limited prompt missing omitted-context note:\n%s", got.User)
	}
	if strings.Contains(got.User, strings.Repeat("CCCC", 40)) {
		t.Error("prompt still contains a context item that should have been dropped")
	}
}

func TestRenderForbidsEmptyAnswerHedgingAndPatches(t *testing.T) {
	reg := mustLoad(t)
	in := sampleInput(model.LangGo)
	for _, id := range reg.IDs() {
		p, _ := reg.Pack(id)
		got, err := p.Render(in)
		if err != nil {
			t.Errorf("pack %q Render: %v", id, err)
			continue
		}
		sys := strings.ToLower(got.System)
		if !strings.Contains(sys, "report nothing") && !strings.Contains(sys, "empty") {
			t.Errorf("pack %q system prompt does not permit an empty answer", id)
		}
		if strings.Contains(sys, "```diff") || strings.Contains(sys, "write a patch") || strings.Contains(sys, "propose a unified") {
			t.Errorf("pack %q asks for a diff", id)
		}
		if !strings.Contains(sys, "discard") && !strings.Contains(sys, "verifiable") {
			t.Errorf("pack %q does not say unverifiable spans are discarded", id)
		}
		if got.Role == "" {
			t.Errorf("pack %q rendered empty role", id)
		}
	}
}

func TestMemoryPackDeclinesPython(t *testing.T) {
	reg := mustLoad(t)
	p, ok := reg.Lookup(ClassMemory, model.LangPython)
	if !ok {
		t.Fatal("Lookup(memory, python) must still return the agnostic pack")
	}
	if p.ID != "memory" {
		t.Fatalf("Lookup(memory, python) = %q, want memory", p.ID)
	}
	in := sampleInput(model.LangPython)
	got, err := p.Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	sys := strings.ToLower(got.System)
	jobEnd := strings.Index(sys, "if language is python")
	if jobEnd < 0 {
		t.Fatal("memory pack must decline python immediately after the job")
	}
	exclusions := strings.Index(sys, "do not report:")
	if exclusions < 0 || jobEnd > exclusions {
		t.Fatal("python decline must be the first rule after the job, before exclusions")
	}
	if !strings.Contains(sys[jobEnd:], "report nothing") {
		t.Error("python decline must tell the model to report nothing")
	}
}

func TestRenderCriticAndSummaryDiscipline(t *testing.T) {
	reg := mustLoad(t)
	critic, err := reg.RenderCritic(CriticInput{
		Finding: model.Finding{
			Title:       "off-by-one",
			Description: "loop walks past the slice",
			Severity:    model.SeverityMajor,
			Confidence:  0.8,
			Path:        "pkg/f.go",
			Line:        12,
			EndLine:     12,
			Evidence: []model.EvidenceSpan{
				{Path: "pkg/f.go", StartLine: 12, EndLine: 12, Snippet: "i <= len(xs)"},
			},
		},
		Language:     model.LangGo,
		Path:         "pkg/f.go",
		Hunk:         "0012| for i := 0; i <= len(xs); i++ {\n",
		Enclosing:    "func Wipe(xs []int) {}\n",
		BudgetTokens: 2000,
	})
	if err != nil {
		t.Fatalf("RenderCritic: %v", err)
	}
	if critic.Role != "critic" {
		t.Errorf("critic role = %q", critic.Role)
	}
	cl := strings.ToLower(critic.System + " " + critic.User)
	if !strings.Contains(cl, "refute") {
		t.Error("critic prompt must ask to refute the finding")
	}
	if !strings.Contains(cl, "off-by-one") {
		t.Error("critic prompt must include the finding title")
	}
	if strings.Contains(cl, "```diff") || strings.Contains(cl, "write a patch") {
		t.Error("critic prompt asks for a patch")
	}
	if !strings.Contains(cl, "do not discover new findings") && !strings.Contains(cl, "do not add bugs") {
		t.Error("critic prompt must forbid new findings")
	}

	empty, err := reg.RenderSummary(SummaryInput{Stats: "files=1"})
	if err != nil {
		t.Fatalf("RenderSummary empty: %v", err)
	}
	if empty.Role != "summary" {
		t.Errorf("summary role = %q", empty.Role)
	}
	sl := strings.ToLower(empty.System + " " + empty.User)
	if !strings.Contains(sl, "no findings") {
		t.Error("summary prompt must permit an empty findings list")
	}
	if strings.Contains(sl, "```diff") || strings.Contains(sl, "write a patch") {
		t.Error("summary prompt asks for a patch")
	}

	full, err := reg.RenderSummary(SummaryInput{
		Stats: "files=1",
		Findings: []model.Finding{
			{RuleID: "z", Path: "b.go", Line: 2, Title: "second", Severity: model.SeverityMinor},
			{RuleID: "a", Path: "a.go", Line: 1, Title: "first", Severity: model.SeverityMajor},
		},
	})
	if err != nil {
		t.Fatalf("RenderSummary: %v", err)
	}
	if !strings.Contains(full.User, "a.go:1") || !strings.Contains(full.User, "b.go:2") {
		t.Errorf("summary missing findings:\n%s", full.User)
	}
	if idxA, idxB := strings.Index(full.User, "a.go:1"), strings.Index(full.User, "b.go:2"); idxA < 0 || idxB < 0 || idxA > idxB {
		t.Error("summary findings must be sorted by path")
	}
}

func TestRenderTriageListsEveryRiskClass(t *testing.T) {
	reg := mustLoad(t)
	got, err := reg.RenderTriage(TriageInput{
		Path:     "pkg/f.go",
		Language: model.LangGo,
		Hunk:     "0001| go handle(ctx)\n",
	})
	if err != nil {
		t.Fatalf("RenderTriage: %v", err)
	}
	for _, class := range AllRiskClasses() {
		if !strings.Contains(got.User, string(class)) && !strings.Contains(got.System, string(class)) {
			t.Errorf("triage prompt missing risk class %s", class)
		}
	}
	if got.Role != "triage" {
		t.Errorf("role = %q, want triage", got.Role)
	}
}

func TestRenderTriageConsideredListsOnlyThoseClasses(t *testing.T) {
	reg := mustLoad(t)
	got, err := reg.RenderTriage(TriageInput{
		Path:       "err.go",
		Language:   model.LangGo,
		Hunk:       "if err != nil { return err }",
		Considered: []string{"error_handling"},
	})
	if err != nil {
		t.Fatalf("RenderTriage: %v", err)
	}
	if !strings.Contains(got.System, "error_handling") {
		t.Errorf("system prompt missing considered class:\n%s", got.System)
	}
	if !strings.Contains(got.System, "correctness") {
		t.Errorf("system prompt missing correctness:\n%s", got.System)
	}
	for _, extra := range []string{"security", "concurrency", "memory", "resource", "performance", "api_contract"} {
		if strings.Contains(got.System, "- "+extra) {
			t.Errorf("system prompt listed decided class %s:\n%s", extra, got.System)
		}
	}
}

func TestRenderGoldens(t *testing.T) {
	reg := mustLoad(t)
	cases := []struct {
		id   string
		lang model.Language
		file string
	}{
		{"correctness", model.LangGo, "review_correctness.txt"},
		{"concurrency.go", model.LangGo, "review_concurrency_go.txt"},
		{"security", model.LangPython, "review_security.txt"},
		{"architecture", model.LangGo, "review_architecture.txt"},
	}
	for _, tc := range cases {
		p, ok := reg.Pack(tc.id)
		if !ok {
			t.Fatalf("missing pack %q", tc.id)
		}
		got, err := p.Render(sampleInput(tc.lang))
		if err != nil {
			t.Fatalf("pack %q: %v", tc.id, err)
		}
		body := got.System + "\n---USER---\n" + got.User
		path := filepath.Join("testdata", "golden", tc.file)
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("mkdir golden: %v", err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatalf("write golden %s: %v", path, err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read golden %s: %v", path, err)
		}
		if !bytes.Equal([]byte(body), want) {
			t.Errorf("golden mismatch %s\n got %d bytes want %d bytes; first divergence follows\n%s",
				tc.file, len(body), len(want), firstDiff(body, string(want)))
		}
	}
}

func firstDiff(got, want string) string {
	n := len(got)
	if len(want) < n {
		n = len(want)
	}
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			start := i - 40
			if start < 0 {
				start = 0
			}
			end := i + 80
			if end > n {
				end = n
			}
			return "at byte " + itoa(i) + "\ngot : " + got[start:end] + "\nwant: " + want[start:end]
		}
	}
	if len(got) != len(want) {
		return "lengths differ"
	}
	return "no visible diff"
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}
