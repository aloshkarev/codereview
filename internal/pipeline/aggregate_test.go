package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/rules"
)

func rankFinding(rule, path, title string, sev model.Severity, conf float64, line int, origin model.Origin) model.Finding {
	return model.Finding{
		RuleID:      rule,
		Path:        path,
		Title:       title,
		Description: title + " description",
		Severity:    sev,
		Confidence:  conf,
		Origin:      origin,
		Line:        line,
		Fingerprint: model.ComputeFingerprint(rule, path, title),
	}
}

func titlesOf(findings []model.Finding) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = f.Title
	}
	return out
}

func TestRankEachTieBreakInIsolation(t *testing.T) {
	cases := []struct {
		name  string
		in    []model.Finding
		blast map[string]int
		want  []string
	}{
		{
			name: "severity descending",
			in: []model.Finding{
				rankFinding("r-minor", "c.go", "minor", model.SeverityMinor, 0.9, 1, model.OriginLLM),
				rankFinding("r-block", "a.go", "blocker", model.SeverityBlocker, 0.5, 9, model.OriginLLM),
				rankFinding("r-major", "b.go", "major", model.SeverityMajor, 0.9, 1, model.OriginLLM),
			},
			want: []string{"blocker", "major", "minor"},
		},
		{
			name: "confidence descending at equal severity",
			in: []model.Finding{
				rankFinding("r-lo", "a.go", "low-conf", model.SeverityMajor, 0.4, 1, model.OriginLLM),
				rankFinding("r-hi", "b.go", "high-conf", model.SeverityMajor, 0.95, 8, model.OriginLLM),
			},
			want: []string{"high-conf", "low-conf"},
		},
		{
			name: "blast descending at equal severity and confidence",
			in: []model.Finding{
				rankFinding("r-leaf", "leaf.go", "leaf", model.SeverityMajor, 0.8, 1, model.OriginLLM),
				rankFinding("r-hub", "hub.go", "hub", model.SeverityMajor, 0.8, 9, model.OriginLLM),
			},
			blast: map[string]int{"hub.go": 12, "leaf.go": 1},
			want:  []string{"hub", "leaf"},
		},
		{
			name: "path ascending at equal rank keys",
			in: []model.Finding{
				rankFinding("r-b", "b.go", "path-b", model.SeverityMajor, 0.8, 3, model.OriginLLM),
				rankFinding("r-a", "a.go", "path-a", model.SeverityMajor, 0.8, 3, model.OriginLLM),
			},
			want: []string{"path-a", "path-b"},
		},
		{
			name: "line ascending at equal path",
			in: []model.Finding{
				rankFinding("r-20", "a.go", "line-20", model.SeverityMajor, 0.8, 20, model.OriginLLM),
				rankFinding("r-5", "a.go", "line-5", model.SeverityMajor, 0.8, 5, model.OriginLLM),
			},
			want: []string{"line-5", "line-20"},
		},
		{
			name: "fingerprint ascending at equal path and line",
			in: []model.Finding{
				func() model.Finding {
					f := rankFinding("r-z", "a.go", "fp-z", model.SeverityMajor, 0.8, 4, model.OriginLLM)
					f.Fingerprint = "fff"
					return f
				}(),
				func() model.Finding {
					f := rankFinding("r-a", "a.go", "fp-a", model.SeverityMajor, 0.8, 4, model.OriginLLM)
					f.Fingerprint = "aaa"
					return f
				}(),
			},
			want: []string{"fp-a", "fp-z"},
		},
		{
			name: "rule id ascending at equal fingerprint",
			in: []model.Finding{
				func() model.Finding {
					f := rankFinding("rule-z", "a.go", "same-title", model.SeverityMajor, 0.8, 4, model.OriginLLM)
					f.Fingerprint = "same"
					f.Title = "rule-z-title"
					return f
				}(),
				func() model.Finding {
					f := rankFinding("rule-a", "a.go", "same-title", model.SeverityMajor, 0.8, 4, model.OriginLLM)
					f.Fingerprint = "same"
					f.Title = "rule-a-title"
					return f
				}(),
			},
			want: []string{"rule-a-title", "rule-z-title"},
		},
		{
			name: "analyzer and llm share one list; blocker llm beats major analyzer",
			in: []model.Finding{
				rankFinding("an", "a.go", "analyzer-major", model.SeverityMajor, 0.99, 1, model.OriginAnalyzer),
				rankFinding("ll", "b.go", "llm-blocker", model.SeverityBlocker, 0.61, 2, model.OriginLLM),
			},
			want: []string{"llm-blocker", "analyzer-major"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Rank(append([]model.Finding(nil), tc.in...), tc.blast)
			if titles := titlesOf(got); strings.Join(titles, ",") != strings.Join(tc.want, ",") {
				t.Errorf("Rank titles = %v, want %v", titles, tc.want)
			}
		})
	}
}

func TestRankDoesNotShuffleEqualItemsAcrossCalls(t *testing.T) {
	in := []model.Finding{
		rankFinding("r2", "b.go", "b", model.SeverityMinor, 0.7, 2, model.OriginAnalyzer),
		rankFinding("r1", "a.go", "a", model.SeverityBlocker, 0.6, 1, model.OriginLLM),
		rankFinding("r3", "a.go", "c", model.SeverityBlocker, 0.6, 8, model.OriginLLM),
	}
	blast := map[string]int{"a.go": 3, "b.go": 9}
	first := titlesOf(Rank(append([]model.Finding(nil), in...), blast))
	reversed := []model.Finding{in[2], in[1], in[0]}
	second := titlesOf(Rank(reversed, blast))
	if strings.Join(first, ",") != strings.Join(second, ",") {
		t.Fatalf("Rank not deterministic: %v vs %v", first, second)
	}
}

func aggregateReview() config.Review {
	cfg := config.Default()
	return cfg.Review
}

func summaryFake(text string) *llm.Fake {
	return llm.NewFake(map[string]string{
		"summary": `{"text":` + jsonQuote(text) + `}`,
	})
}

func jsonQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func addedFile(path string, lines ...int) model.FileChange {
	hunkLines := make([]model.Line, 0, len(lines))
	for _, n := range lines {
		hunkLines = append(hunkLines, model.Line{Kind: model.LineAdded, NewLine: n, Text: "x"})
	}
	start := 1
	if len(lines) > 0 {
		start = lines[0]
	}
	return model.FileChange{
		OldPath:  path,
		NewPath:  path,
		Kind:     model.ChangeModified,
		Language: model.LangGo,
		Hunks:    []model.Hunk{{NewStart: start, NewCount: len(lines), Lines: hunkLines}},
	}
}

func runAggregate(t *testing.T, client llm.Completer, review config.Review, st *State) *report.Report {
	t.Helper()
	if client == nil {
		client = summaryFake("canned summary")
	}
	agg := NewAggregate(client, nil, review, slog.New(slog.DiscardHandler))
	if err := agg.Run(context.Background(), st); err != nil {
		t.Fatalf("Aggregate.Run: %v", err)
	}
	if st.Report == nil {
		t.Fatal("State.Report is nil")
	}
	return st.Report
}

func TestAggregatePerFileCapBindsAndRecordsDrop(t *testing.T) {
	review := aggregateReview()
	review.MaxFindingsPerFile = 1
	review.MaxFindingsTotal = 25
	aHi := rankFinding("hi", "a.go", "keep-a", model.SeverityBlocker, 0.9, 1, model.OriginLLM)
	aLo := rankFinding("lo", "a.go", "drop-a", model.SeverityMinor, 0.9, 2, model.OriginLLM)
	b := rankFinding("b", "b.go", "keep-b", model.SeverityMajor, 0.9, 1, model.OriginLLM)
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{
			addedFile("a.go", 1, 2),
			addedFile("b.go", 1),
		}},
		LLM: []model.Finding{aLo, b, aHi},
	}
	rep := runAggregate(t, nil, review, st)
	if len(rep.Findings) != 2 {
		t.Fatalf("retained = %d, want 2", len(rep.Findings))
	}
	if titlesOf(rep.Findings)[0] != "keep-a" || titlesOf(rep.Findings)[1] != "keep-b" {
		t.Errorf("retained titles = %v, want [keep-a keep-b]", titlesOf(rep.Findings))
	}
	if rep.CappedTotal != 1 {
		t.Errorf("CappedTotal = %d, want 1", rep.CappedTotal)
	}
	if rep.CappedByFile["a.go"] != 1 {
		t.Errorf("CappedByFile[a.go] = %d, want 1", rep.CappedByFile["a.go"])
	}
	if !notesContain(st.Notes, "a.go") || !notesContain(st.Notes, "per-file") {
		t.Errorf("notes %v must record the per-file drop for a.go", st.Notes)
	}
	found := false
	for _, d := range rep.Capped {
		if d.Finding.Title == "drop-a" && d.Reason == "per_file_cap" {
			found = true
		}
	}
	if !found {
		t.Errorf("Capped missing drop-a per_file_cap: %+v", rep.Capped)
	}
}

func TestAggregateTotalCapBindsAfterPerFile(t *testing.T) {
	review := aggregateReview()
	review.MaxFindingsPerFile = 5
	review.MaxFindingsTotal = 1
	a := rankFinding("a", "a.go", "keep", model.SeverityBlocker, 0.9, 1, model.OriginLLM)
	b := rankFinding("b", "b.go", "drop-total", model.SeverityMinor, 0.9, 1, model.OriginLLM)
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1), addedFile("b.go", 1)}},
		LLM:    []model.Finding{b, a},
	}
	rep := runAggregate(t, nil, review, st)
	if len(rep.Findings) != 1 || rep.Findings[0].Title != "keep" {
		t.Fatalf("retained = %v, want [keep]", titlesOf(rep.Findings))
	}
	if rep.CappedTotal != 1 {
		t.Errorf("CappedTotal = %d, want 1", rep.CappedTotal)
	}
	if !notesContain(st.Notes, "total cap") {
		t.Errorf("notes %v must record the total cap", st.Notes)
	}
	found := false
	for _, d := range rep.Capped {
		if d.Finding.Title == "drop-total" && d.Reason == "total_cap" {
			found = true
		}
	}
	if !found {
		t.Errorf("Capped missing drop-total total_cap: %+v", rep.Capped)
	}
}

func TestAggregateExplicitZeroCapHonoured(t *testing.T) {
	review := aggregateReview()
	review.MaxFindingsPerFile = 0
	review.MaxFindingsTotal = 25
	off := false
	review.Aggregate.SummaryLLM = &off
	f := rankFinding("r", "a.go", "withheld", model.SeverityBlocker, 0.99, 1, model.OriginLLM)
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1)}},
		LLM:    []model.Finding{f},
	}
	rep := runAggregate(t, llm.NewFake(nil), review, st)
	if len(rep.Findings) != 0 {
		t.Fatalf("cap 0 retained %v, want none", titlesOf(rep.Findings))
	}
	if rep.CappedTotal != 1 {
		t.Errorf("CappedTotal = %d, want 1", rep.CappedTotal)
	}
	if !strings.Contains(st.Summary, "1") || !strings.Contains(strings.ToLower(st.Summary), "withheld") {
		t.Errorf("summary %q must say a finding was withheld", st.Summary)
	}
}

func TestAggregateSummaryUsesTemplateAndRole(t *testing.T) {
	review := aggregateReview()
	client := summaryFake("canned summary of retained findings")
	f := rankFinding("crev.correctness.off-by-one", "pkg/f.go", "off-by-one", model.SeverityMajor, 0.8, 4, model.OriginLLM)
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("pkg/f.go", 4)}},
		LLM:    []model.Finding{f},
	}
	rep := runAggregate(t, client, review, st)
	if st.Summary != "canned summary of retained findings" {
		t.Errorf("State.Summary = %q", st.Summary)
	}
	if rep.Summary != st.Summary {
		t.Errorf("Report.Summary = %q, want State.Summary", rep.Summary)
	}
	if rep.SummaryFallback {
		t.Error("SummaryFallback = true, want false for a successful LLM summary")
	}
	if len(client.Requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(client.Requests))
	}
	req := client.Requests[0]
	if req.Role != "summary" {
		t.Errorf("role = %q, want summary", req.Role)
	}
	if !strings.Contains(req.User, "off-by-one") || !strings.Contains(req.User, "pkg/f.go") {
		t.Errorf("user prompt missing retained finding:\n%s", req.User)
	}
	if !strings.Contains(req.User, "Run statistics:") {
		t.Errorf("user prompt missing template stats block:\n%s", req.User)
	}
}

func TestAggregateSummaryLLMFailureUsesMarkedFallback(t *testing.T) {
	review := aggregateReview()
	client := llm.NewFake(nil)
	a := rankFinding("r", "a.go", "kept", model.SeverityMajor, 0.8, 1, model.OriginLLM)
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1)}},
		LLM:    []model.Finding{a},
		ReviewRun: &ReviewRun{
			Records: []PassRecord{{Outcome: OutcomeOK, Ran: true}},
		},
	}
	rep := runAggregate(t, client, review, st)
	if !rep.SummaryFallback {
		t.Error("SummaryFallback = false, want true")
	}
	if !strings.Contains(rep.Summary, "1") {
		t.Errorf("fallback summary %q must contain the retained count", rep.Summary)
	}
	if !notesContain(st.Notes, "fallback") {
		t.Errorf("notes %v must mark the deterministic fallback", st.Notes)
	}
}

func TestAggregateDegradedUpstreamReachesReportAndEveryRenderer(t *testing.T) {
	review := aggregateReview()
	st := allFailState()
	rep := runAggregate(t, nil, review, st)
	if !rep.Degraded || !rep.Incomplete {
		t.Fatalf("Degraded=%v Incomplete=%v, want both true", rep.Degraded, rep.Incomplete)
	}
	if rep.PassesCompleted != 0 || rep.PassesPlanned != 2 || rep.PassesFailed != 2 {
		t.Errorf("passes completed/planned/failed = %d/%d/%d, want 0/2/2",
			rep.PassesCompleted, rep.PassesPlanned, rep.PassesFailed)
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("all-fail retained findings = %v", titlesOf(rep.Findings))
	}

	md := report.Markdown(rep)
	if !strings.Contains(md, "Incomplete review") {
		t.Errorf("markdown missing Incomplete review banner:\n%s", md)
	}
	if strings.Contains(md, "no findings\n") && !strings.Contains(md, "did not complete") {
		t.Errorf("markdown still looks like a clean empty review:\n%s", md)
	}
	if !strings.Contains(md, "0 of 2") {
		t.Errorf("markdown missing 0 of 2 completion:\n%s", md)
	}

	cc, err := report.CodeClimate(rep)
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	if !bytes.Contains(cc, []byte(report.HonestyIncompleteRuleID)) {
		t.Errorf("code climate missing honesty issue:\n%s", cc)
	}

	sastRep := *rep
	sastRep.GeneratedAt = time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	sast, err := report.SAST(&sastRep, "15.2.1")
	if err != nil {
		t.Fatalf("SAST: %v", err)
	}
	if !bytes.Contains(sast, []byte(report.HonestyIncompleteRuleID)) {
		t.Errorf("sast missing honesty vulnerability:\n%s", sast)
	}
	if bytes.Contains(sast, []byte(`"status": "failed"`)) {
		t.Errorf("sast status failed would drop vulns in GitLab; got:\n%s", sast)
	}

	sarif, err := report.SARIF(rep)
	if err != nil {
		t.Fatalf("SARIF: %v", err)
	}
	if !bytes.Contains(sarif, []byte(report.HonestyIncompleteRuleID)) {
		t.Errorf("sarif missing honesty result:\n%s", sarif)
	}
}

func TestAggregateAllFailCannotBeMistakenForClean(t *testing.T) {
	review := aggregateReview()
	st := allFailState()
	rep := runAggregate(t, nil, review, st)
	md := report.Markdown(rep)
	cc, err := report.CodeClimate(rep)
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	if rep.ExceedsGate("critical") {
		t.Error("ExceedsGate must stay findings-only; all-fail has no findings")
	}
	if !rep.GateFailed {
		t.Error("GateFailed = false, want true so T19 cannot publish success")
	}
	if !strings.Contains(rep.Summary, "not a clean review") || !strings.Contains(rep.Summary, "0 of 2") {
		t.Errorf("Report.Summary still looks clean: %q", rep.Summary)
	}
	if !rep.FailsCommitStatus(review.FailOn, true) {
		t.Error("FailsCommitStatus(degraded=true) = false, want true")
	}
	if strings.Contains(md, "no findings\n") && !strings.Contains(strings.ToLower(md), "not a clean review") && !strings.Contains(md, "did not complete") {
		t.Errorf("operator markdown looks clean:\n%s", md)
	}
	var issues []map[string]any
	if err := json.Unmarshal(cc, &issues); err != nil {
		t.Fatalf("codeclimate json: %v", err)
	}
	if len(issues) == 0 {
		t.Fatal("code climate empty array looks like a clean scan")
	}
}

func TestAggregateGateCleanAboveThresholdAndDegraded(t *testing.T) {
	review := aggregateReview()
	review.FailOn = "critical"

	clean := &State{Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1)}}}
	cleanRep := runAggregate(t, nil, review, clean)
	if cleanRep.Degraded || cleanRep.GateFailed || cleanRep.FailsCommitStatus(review.FailOn, true) {
		t.Errorf("clean run GateFailed=%v Degraded=%v", cleanRep.GateFailed, cleanRep.Degraded)
	}
	md := report.Markdown(cleanRep)
	if strings.Contains(md, "Incomplete review") {
		t.Errorf("clean run markdown is alarming:\n%s", md)
	}

	hot := rankFinding("r", "a.go", "blocker", model.SeverityBlocker, 0.9, 1, model.OriginLLM)
	hotSt := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1)}},
		LLM:    []model.Finding{hot},
	}
	hotRep := runAggregate(t, nil, review, hotSt)
	if !hotRep.ExceedsGate(review.FailOn) || !hotRep.GateFailed {
		t.Errorf("above-threshold GateFailed=%v ExceedsGate=%v", hotRep.GateFailed, hotRep.ExceedsGate(review.FailOn))
	}

	fail := allFailState()
	failRep := runAggregate(t, nil, review, fail)
	if failRep.ExceedsGate(review.FailOn) {
		t.Error("all-fail ExceedsGate true; findings-only gate must be false")
	}
	if !failRep.FailsCommitStatus(review.FailOn, true) {
		t.Error("all-fail must fail commit status when fail_on_degraded")
	}
	if failRep.FailsCommitStatus(review.FailOn, false) {
		t.Error("all-fail must not fail commit status when fail_on_degraded is false")
	}
}

func TestAggregateOutputDeterministicUnderScrambledInput(t *testing.T) {
	review := aggregateReview()
	review.MaxFindingsPerFile = 2
	review.MaxFindingsTotal = 3
	findings := []model.Finding{
		rankFinding("r1", "b.go", "b-major", model.SeverityMajor, 0.7, 2, model.OriginAnalyzer),
		rankFinding("r2", "a.go", "a-block", model.SeverityBlocker, 0.6, 1, model.OriginLLM),
		rankFinding("r3", "a.go", "a-minor", model.SeverityMinor, 0.99, 3, model.OriginLLM),
		rankFinding("r4", "c.go", "c-info", model.SeverityInfo, 0.9, 1, model.OriginAnalyzer),
	}
	mk := func(in []model.Finding) []byte {
		st := &State{
			Change: &model.ChangeSet{Files: []model.FileChange{
				addedFile("a.go", 1, 3),
				addedFile("b.go", 2),
				addedFile("c.go", 1),
			}},
			LLM:      in,
			Analyzer: nil,
		}
		// Disable the LLM so the summary is the deterministic fallback.
		falseVal := false
		review.Aggregate.SummaryLLM = &falseVal
		rep := runAggregate(t, llm.NewFake(nil), review, st)
		raw, err := json.Marshal(struct {
			Findings []model.Finding
			Summary  string
			Notes    []string
			Stats    report.Stats
			Degraded bool
			Capped   int
		}{rep.Findings, rep.Summary, rep.Notes, st.Stats, rep.Degraded, rep.CappedTotal})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}
	base := mk(append([]model.Finding(nil), findings...))
	rev := []model.Finding{findings[3], findings[2], findings[1], findings[0]}
	if !bytes.Equal(base, mk(rev)) {
		t.Fatal("reversed input produced a different report")
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 5; i++ {
		shuffled := append([]model.Finding(nil), findings...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		if !bytes.Equal(base, mk(shuffled)) {
			t.Fatalf("shuffle %d produced a different report", i)
		}
	}
}

func TestAggregateStatsMatchRetainedFindings(t *testing.T) {
	review := aggregateReview()
	review.MaxFindingsPerFile = 1
	a := rankFinding("r1", "a.go", "keep", model.SeverityMajor, 0.8, 1, model.OriginLLM)
	b := rankFinding("r2", "a.go", "drop", model.SeverityMinor, 0.8, 2, model.OriginAnalyzer)
	st := &State{
		Change:   &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1, 2)}},
		LLM:      []model.Finding{a},
		Analyzer: []model.Finding{b},
	}
	rep := runAggregate(t, nil, review, st)
	if st.Stats.TotalFindings != 1 {
		t.Errorf("Stats.TotalFindings = %d, want 1 (retained only)", st.Stats.TotalFindings)
	}
	if st.Stats.BySeverity[model.SeverityMajor] != 1 || st.Stats.BySeverity[model.SeverityMinor] != 0 {
		t.Errorf("BySeverity = %v", st.Stats.BySeverity)
	}
	if st.Stats.ByOrigin[model.OriginLLM] != 1 {
		t.Errorf("ByOrigin = %v", st.Stats.ByOrigin)
	}
	if !rep.Findings[0].InlineEligible {
		t.Error("added-line finding must be inline eligible")
	}
}

func TestAggregateOutOfDiffIsNotInlineEligible(t *testing.T) {
	review := aggregateReview()
	f := rankFinding("r", "a.go", "outside", model.SeverityMajor, 0.8, 99, model.OriginLLM)
	f.VerifyNotes = []string{"out-of-diff"}
	st := &State{
		Change: &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1)}},
		LLM:    []model.Finding{f},
	}
	rep := runAggregate(t, nil, review, st)
	if len(rep.Findings) != 1 {
		t.Fatalf("retained = %d, want 1 (out-of-diff is kept)", len(rep.Findings))
	}
	if rep.Findings[0].InlineEligible {
		t.Error("out-of-diff finding is inline eligible")
	}
}

func TestAggregateMergesAnalyzerAndLLM(t *testing.T) {
	review := aggregateReview()
	an := rankFinding("govet", "a.go", "analyzer", model.SeverityMinor, 1, 1, model.OriginAnalyzer)
	ll := rankFinding("crev.x", "a.go", "llm", model.SeverityMajor, 0.8, 2, model.OriginLLM)
	st := &State{
		Change:   &model.ChangeSet{Files: []model.FileChange{addedFile("a.go", 1, 2)}},
		Analyzer: []model.Finding{an},
		LLM:      []model.Finding{ll},
	}
	rep := runAggregate(t, nil, review, st)
	if got := titlesOf(rep.Findings); strings.Join(got, ",") != "llm,analyzer" {
		t.Errorf("merged order = %v, want [llm analyzer]", got)
	}
}

func allFailState() *State {
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: "a.go", Language: model.LangGo}
	note := "review: 0 of 2 planned passes completed (2 failed, 0 dropped)"
	return &State{
		Change: &model.ChangeSet{
			ProjectPath: "group/project",
			MRIID:       7,
			Files:       []model.FileChange{addedFile("a.go", 1)},
		},
		ReviewRun: &ReviewRun{
			Records: []PassRecord{
				{Pass: Pass{Ref: ref, Class: rules.ClassCorrectness}, Outcome: OutcomeError, Ran: true, Reason: "HTTP 503"},
				{Pass: Pass{Ref: ref, Class: rules.ClassSecurity}, Outcome: OutcomeTimeout, Ran: true, Reason: "deadline"},
			},
			Degraded: true,
			Notes:    []string{note},
			Usage:    llm.Usage{CompletionsByTier: [4]int{0, 0, 0, 2}},
		},
		Plan: &Plan{
			Hunks: []HunkPlan{{
				Ref:    ref,
				Passes: []Pass{{Ref: ref, Class: rules.ClassCorrectness}, {Ref: ref, Class: rules.ClassSecurity}},
			}},
		},
		Notes: []string{note},
		VerifyRun: &VerifyRun{
			Degraded: true,
			Notes:    []string{"verify: critic unavailable"},
		},
	}
}

func notesContain(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(strings.ToLower(n), strings.ToLower(sub)) {
			return true
		}
	}
	return false
}
