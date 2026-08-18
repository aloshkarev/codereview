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
	inA.Extra = map[string]string{"zeta": "Z", "alpha": "A"}
	inB := sampleInput(model.LangGo)
	inB.Extra = map[string]string{"alpha": "A", "zeta": "Z"}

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
	if !strings.Contains(got.User, "... truncated") && !strings.Contains(got.User, "omitted") && !strings.Contains(got.User, "dropped") {
		t.Fatalf("budget-limited prompt does not mark truncation or dropped items:\n%s", got.User)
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
