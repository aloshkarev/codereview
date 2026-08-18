package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

type panicCompleter struct{}

func (panicCompleter) Complete(context.Context, llm.Request) (llm.Response, error) {
	panic("llm.Complete must not be called")
}
func (panicCompleter) Usage() llm.Usage { return llm.Usage{} }
func (panicCompleter) Close() error     { return nil }

func testRegistry(t *testing.T) *rules.Registry {
	t.Helper()
	reg, err := rules.Load()
	if err != nil {
		t.Fatalf("rules.Load: %v", err)
	}
	return reg
}

func testReview() config.Review {
	cfg := config.Default()
	return cfg.Review
}

func fileChange(path string, lang model.Language, lines ...string) model.FileChange {
	return model.FileChange{
		OldPath:  path,
		NewPath:  path,
		Kind:     model.ChangeModified,
		Language: lang,
		Hunks:    []model.Hunk{addedHunk(lines...)},
	}
}

func runPlan(t *testing.T, client llm.Completer, review config.Review, st *State, ctxMap map[HunkRef]revctx.Pack) *Plan {
	t.Helper()
	tr := NewTriage(Options{
		Client:   client,
		Registry: testRegistry(t),
		Review:   review,
		Context:  ctxMap,
		Log:      slog.New(slog.DiscardHandler),
	})
	if err := tr.Run(context.Background(), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Plan == nil {
		t.Fatal("Plan is nil")
	}
	return st.Plan
}

func TestTriageDoesNotConsultModelOnCertainHunk(t *testing.T) {
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("sync.go", model.LangGo, "mu.Lock()", "shared++", "mu.Unlock()"),
	}}}
	plan := runPlan(t, panicCompleter{}, review, st, nil)
	h := plan.Hunks[0]
	assertClass(t, h.Decisions, rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, h.Decisions, rules.ClassCorrectness, StatusSelect, ReasonAlwaysCorrectness)
	assertClass(t, h.Decisions, rules.ClassErrorHandling, StatusReject, ReasonNoError)
	if plan.Degraded {
		t.Error("certain hunk must not mark the plan degraded")
	}
}

func TestTriageConsultsModelOnlyForAmbiguousHunk(t *testing.T) {
	fake := llm.NewFake(map[string]string{
		"triage": `{"classes":["correctness","error_handling"]}`,
	})
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("ok.go", model.LangGo, "x := 1"),
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, fake, review, st, nil)
	if len(fake.Requests) != 1 {
		t.Fatalf("Complete calls = %d, want 1 (ambiguous hunk only)", len(fake.Requests))
	}
	if fake.Requests[0].Role != "triage" {
		t.Errorf("role = %q, want triage", fake.Requests[0].Role)
	}
	if fake.Requests[0].Schema == nil || fake.Requests[0].Schema.Name != "triage_classes" {
		t.Errorf("schema = %+v, want triage_classes from rules", fake.Requests[0].Schema)
	}
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusReject, ReasonNoError)
	assertClass(t, plan.Hunks[1].Decisions, rules.ClassErrorHandling, StatusSelect, ReasonModelSelected)
}

func TestTriageModelCannotOverrideRuleReject(t *testing.T) {
	fake := llm.NewFake(map[string]string{
		"triage": `{"classes":["correctness","error_handling","security","concurrency"]}`,
	})
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, fake, review, st, nil)
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusSelect, ReasonModelSelected)
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassSecurity, StatusReject, ReasonNoSecurity)
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassConcurrency, StatusReject, ReasonNoConcurrency)
}

func TestTriageModelNotSelectedOnAmbiguousClass(t *testing.T) {
	fake := llm.NewFake(map[string]string{
		"triage": `{"classes":["correctness"]}`,
	})
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, fake, review, st, nil)
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusReject, ReasonModelNotSelected)
	if plan.Degraded {
		t.Error("successful consult must not degrade")
	}
}

func TestTriagePythonPlanNeverIncludesMemoryPass(t *testing.T) {
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("m.py", model.LangPython, "buf = bytearray(256)", "n = ctypes.c_int()"),
	}}}
	plan := runPlan(t, panicCompleter{}, review, st, nil)
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassMemory, StatusReject, ReasonPythonNoMemory)
	for _, p := range plan.Hunks[0].Passes {
		if p.Class == rules.ClassMemory {
			t.Fatalf("python hunk selected memory pack %s", p.PackID)
		}
	}
}

func TestTriageModelUnavailableDegradesToRules(t *testing.T) {
	fake := llm.NewFake(nil)
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, fake, review, st, nil)
	if !plan.Degraded {
		t.Fatal("plan.Degraded = false, want true")
	}
	if !plan.Hunks[0].Degraded {
		t.Fatal("hunk Degraded = false, want true")
	}
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusSelect, ReasonErrorAmbiguous)
	if len(plan.Notes) == 0 {
		t.Fatal("degraded plan must record a note")
	}
	joined := strings.Join(plan.Notes, " ")
	if strings.Contains(joined, "if err") {
		t.Errorf("note leaked hunk text: %q", joined)
	}
}

func TestTriageSchemaInvalidDegradesToRules(t *testing.T) {
	fake := llm.NewFake(map[string]string{
		"triage": `{"nope": true}`,
	})
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, fake, review, st, nil)
	if !plan.Degraded {
		t.Fatal("plan.Degraded = false, want true on schema error")
	}
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusSelect, ReasonErrorAmbiguous)
}

func TestTriageConsultDisabledIsDeterministicRulesOnly(t *testing.T) {
	off := false
	review := testReview()
	review.Triage.ConsultModel = &off
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("err.go", model.LangGo, "if err != nil {", "    return err", "}"),
	}}}
	plan := runPlan(t, panicCompleter{}, review, st, nil)
	if plan.Degraded {
		t.Error("intentional disable must not set Degraded")
	}
	assertClass(t, plan.Hunks[0].Decisions, rules.ClassErrorHandling, StatusSelect, ReasonErrorAmbiguous)
	first := encodePlan(t, plan)
	for i := 0; i < 5; i++ {
		st2 := &State{Change: st.Change}
		p := runPlan(t, panicCompleter{}, review, st2, nil)
		got := encodePlan(t, p)
		if !bytes.Equal(first, got) {
			t.Fatalf("run %d produced a different plan", i)
		}
	}
}

func TestTriagePassCapDropsLowestRankedAndRecordsDrop(t *testing.T) {
	capN := 2
	review := testReview()
	review.Triage.MaxPasses = &capN
	off := false
	review.Triage.ConsultModel = &off
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{
			fileChange("flagged.go", model.LangGo, "mu.Lock()", "shared++", "mu.Unlock()"),
			fileChange("clean.go", model.LangGo, "mu.Lock()", "shared++", "mu.Unlock()"),
		}},
		Analyzer: []model.Finding{{
			RuleID:   "copylocks",
			Category: "analyzer",
			Path:     "flagged.go",
			Line:     1,
			Severity: model.SeverityMajor,
			Origin:   model.OriginAnalyzer,
			Title:    "mutex copied",
		}},
	}
	plan := runPlan(t, panicCompleter{}, review, st, nil)
	if len(plan.Dropped) == 0 {
		t.Fatal("expected dropped passes under the cap")
	}
	kept := map[string]int{}
	for _, h := range plan.Hunks {
		for _, p := range h.Passes {
			kept[p.Ref.Path]++
		}
	}
	if kept["flagged.go"] != 2 {
		t.Errorf("flagged.go kept %d passes, want 2", kept["flagged.go"])
	}
	if kept["clean.go"] != 0 {
		t.Errorf("clean.go kept %d passes, want 0 (lower rank)", kept["clean.go"])
	}
	for _, d := range plan.Dropped {
		if d.Reason != ReasonBudgetDropped {
			t.Errorf("drop reason = %q, want %s", d.Reason, ReasonBudgetDropped)
		}
		if d.Pass.Ref.Path != "clean.go" {
			t.Errorf("dropped path = %q, want clean.go", d.Pass.Ref.Path)
		}
	}
}

func TestTriageNonFreshContextMarksDecision(t *testing.T) {
	off := false
	review := testReview()
	review.Triage.ConsultModel = &off
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("api.go", model.LangGo, "    return x + 1"),
	}}}
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: "api.go", Language: model.LangGo}
	ctxMap := map[HunkRef]revctx.Pack{
		ref: {
			Freshness: revctx.FreshnessStale,
			Items: []revctx.Item{{
				Kind:    revctx.KindCallers,
				Path:    "caller.go",
				Symbol:  "Caller",
				Content: "Public()",
			}},
		},
	}
	tr := NewTriage(Options{
		Client:   panicCompleter{},
		Registry: testRegistry(t),
		Review:   review,
		Context:  ctxMap,
		Symbols: map[HunkRef][]lang.Symbol{
			ref: {{
				Name:      "Public",
				Kind:      lang.SymbolFunction,
				Path:      "api.go",
				StartLine: 1,
				EndLine:   10,
				Signature: "func Public() int",
			}},
		},
		Log: slog.New(slog.DiscardHandler),
	})
	if err := tr.Run(context.Background(), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	plan := st.Plan
	if plan == nil {
		t.Fatal("Plan is nil")
	}
	h := plan.Hunks[0]
	if h.ContextFreshness != revctx.FreshnessStale {
		t.Errorf("ContextFreshness = %q, want stale", h.ContextFreshness)
	}
	if !h.UsedStaleContext {
		t.Error("UsedStaleContext = false, want true")
	}
}

func TestTriagePlanOrderIsByteStableAcrossRepeatsAndMapInsertion(t *testing.T) {
	off := false
	review := testReview()
	review.Triage.ConsultModel = &off
	filesA := []model.FileChange{
		fileChange("a.go", model.LangGo, "mu.Lock()"),
		fileChange("b.go", model.LangGo, "x := 1"),
		fileChange("c.go", model.LangGo, `f, err := os.Open(p)`),
	}
	findingsA := []model.Finding{
		{Path: "a.go", Line: 1, RuleID: "z", Origin: model.OriginAnalyzer},
		{Path: "c.go", Line: 1, RuleID: "a", Origin: model.OriginAnalyzer},
	}
	findingsB := []model.Finding{
		{Path: "c.go", Line: 1, RuleID: "a", Origin: model.OriginAnalyzer},
		{Path: "a.go", Line: 1, RuleID: "z", Origin: model.OriginAnalyzer},
	}
	stA := &State{Change: &model.ChangeSet{Files: filesA}, Analyzer: findingsA}
	planA := runPlan(t, panicCompleter{}, review, stA, nil)
	encA := encodePlan(t, planA)
	stB := &State{Change: &model.ChangeSet{Files: filesA}, Analyzer: findingsB}
	planB := runPlan(t, panicCompleter{}, review, stB, nil)
	encB := encodePlan(t, planB)
	if !bytes.Equal(encA, encB) {
		t.Fatalf("plan changed with finding insertion order\nA=%s\nB=%s", encA, encB)
	}
	for i := 0; i < 8; i++ {
		st := &State{Change: &model.ChangeSet{Files: filesA}, Analyzer: findingsA}
		got := encodePlan(t, runPlan(t, panicCompleter{}, review, st, nil))
		if !bytes.Equal(encA, got) {
			t.Fatalf("repeat %d drifted", i)
		}
	}
}

func TestTriageBoundedConcurrencySamePlan(t *testing.T) {
	n := 2
	off := false
	review := testReview()
	review.Triage.ConsultModel = &off
	review.Triage.MaxConcurrency = &n
	var files []model.FileChange
	for _, name := range []string{"e.go", "d.go", "c.go", "b.go", "a.go"} {
		files = append(files, fileChange(name, model.LangGo, "x := 1", "y := 2"))
	}
	st := &State{Change: &model.ChangeSet{Files: files}}
	first := encodePlan(t, runPlan(t, panicCompleter{}, review, st, nil))
	for i := 0; i < 10; i++ {
		st := &State{Change: &model.ChangeSet{Files: append([]model.FileChange(nil), files...)}}
		got := encodePlan(t, runPlan(t, panicCompleter{}, review, st, nil))
		if !bytes.Equal(first, got) {
			t.Fatalf("run %d produced a different plan under bounded concurrency", i)
		}
	}
}

func TestTriageGoConcurrencyUsesLanguagePack(t *testing.T) {
	review := testReview()
	st := &State{Change: &model.ChangeSet{Files: []model.FileChange{
		fileChange("sync.go", model.LangGo, "mu.Lock()"),
	}}}
	plan := runPlan(t, panicCompleter{}, review, st, nil)
	found := false
	for _, p := range plan.Hunks[0].Passes {
		if p.Class == rules.ClassConcurrency {
			found = true
			if p.PackID != "concurrency.go" {
				t.Errorf("concurrency pack = %q, want concurrency.go", p.PackID)
			}
		}
	}
	if !found {
		t.Fatal("expected a concurrency pass")
	}
}

func encodePlan(t *testing.T, p *Plan) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}
