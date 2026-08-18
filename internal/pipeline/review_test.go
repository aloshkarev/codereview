package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	wipePath = "pkg/f.go"
	wipeLine = `for i := 0; i <= len(xs); i++ {`
	wipeBody = `xs[i] = 0`
)

func wipeHunk() model.Hunk {
	return model.Hunk{
		NewStart: 12,
		NewCount: 2,
		Lines: []model.Line{
			{Kind: model.LineAdded, NewLine: 12, Text: wipeLine},
			{Kind: model.LineAdded, NewLine: 13, Text: wipeBody},
		},
	}
}

func correctnessPass(path string) Pass {
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: path, Language: model.LangGo}
	return Pass{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"}
}

func newReviewState(path string, hunk model.Hunk, passes []Pass) *State {
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: path, Language: model.LangGo}
	ps := append([]Pass(nil), passes...)
	for i := range ps {
		ps[i].Ref = ref
	}
	return &State{
		Change: &model.ChangeSet{
			Title: "fix wipe",
			Files: []model.FileChange{{
				OldPath:  path,
				NewPath:  path,
				Kind:     model.ChangeModified,
				Language: model.LangGo,
				Hunks:    []model.Hunk{hunk},
			}},
		},
		Plan: &Plan{
			Hunks: []HunkPlan{{
				Ref:              ref,
				Passes:           ps,
				ContextFreshness: revctx.FreshnessFresh,
			}},
		},
	}
}

func findingJSON(ruleID, title, sev string, conf float64, path string, start, end int, snippet string) string {
	return fmt.Sprintf(
		`{"rule_id":%q,"title":%q,"description":%q,"severity":%q,"confidence":%v,"path":%q,"start_line":%d,"end_line":%d,"evidence":[{"path":%q,"start_line":%d,"end_line":%d,"snippet":%q}],"suggestion":"fix the bound","cwe":"CWE-119"}`,
		ruleID, title, title+" description", sev, conf, path, start, end, path, start, end, snippet,
	)
}

func findingsBody(objs ...string) string {
	return `{"findings":[` + strings.Join(objs, ",") + `]}`
}

type scriptedLLM struct {
	fn       func(ctx context.Context, req llm.Request) (llm.Response, error)
	mu       sync.Mutex
	Requests []llm.Request
}

func (s *scriptedLLM) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return llm.Response{}, fmt.Errorf("llm: %w", err)
	}
	s.mu.Lock()
	s.Requests = append(s.Requests, req)
	s.mu.Unlock()
	return s.fn(ctx, req)
}
func (s *scriptedLLM) Usage() llm.Usage { return llm.Usage{} }
func (s *scriptedLLM) Close() error     { return nil }

type stubProvider struct {
	mu     sync.Mutex
	n      int
	kinds  []revctx.Kind
	pack   revctx.Pack
	byKind map[revctx.Kind]revctx.Pack
}

func (s *stubProvider) Name() string { return "stub" }
func (s *stubProvider) Close() error { return nil }
func (s *stubProvider) Fetch(_ context.Context, req revctx.Request) (revctx.Pack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	s.kinds = append(s.kinds, req.Kind)
	if s.byKind != nil {
		if p, ok := s.byKind[req.Kind]; ok {
			return p, nil
		}
	}
	return s.pack, nil
}

func runReview(t *testing.T, opts ReviewOptions, st *State) error {
	t.Helper()
	if opts.Registry == nil {
		opts.Registry = testRegistry(t)
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	r := NewReview(opts)
	return r.Run(context.Background(), st)
}

func TestReviewExecutesPlanIntoFindings(t *testing.T) {
	body := findingsBody(
		findingJSON("crev.correctness.off-by-one", "off-by-one", "major", 0.82, wipePath, 12, 12, wipeLine),
		findingJSON("crev.correctness.zero-write", "zero write", "minor", 0.71, wipePath, 13, 13, wipeBody),
	)
	fake := llm.NewFake(map[string]string{"review": body})
	review := testReview()
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	if err := runReview(t, ReviewOptions{Client: fake, Review: review, MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(fake.Requests))
	}
	if fake.Requests[0].Role != "review" {
		t.Errorf("role = %q, want review", fake.Requests[0].Role)
	}
	if fake.Requests[0].Schema == nil || fake.Requests[0].Schema.Name != "correctness_findings" {
		t.Errorf("schema = %+v, want correctness_findings", fake.Requests[0].Schema)
	}
	if !strings.Contains(fake.Requests[0].User, "0012| "+wipeLine) {
		t.Errorf("user prompt missing numbered hunk line:\n%s", fake.Requests[0].User)
	}
	if len(st.LLM) != 2 {
		t.Fatalf("findings = %d, want 2", len(st.LLM))
	}
	wantFP0 := model.ComputeFingerprint("crev.correctness.off-by-one", wipePath, wipeLine)
	wantFP1 := model.ComputeFingerprint("crev.correctness.zero-write", wipePath, wipeBody)
	f0, f1 := st.LLM[0], st.LLM[1]
	if f0.Path != wipePath || f0.Line != 12 || f0.EndLine != 12 {
		t.Errorf("finding 0 location = %s:%d-%d", f0.Path, f0.Line, f0.EndLine)
	}
	if f0.Severity != model.SeverityMajor {
		t.Errorf("finding 0 severity = %s, want major", f0.Severity)
	}
	if f0.Category != "correctness" {
		t.Errorf("finding 0 category = %q, want correctness", f0.Category)
	}
	if f0.Origin != model.OriginLLM {
		t.Errorf("finding 0 origin = %q, want llm", f0.Origin)
	}
	if f0.Tool != "fake" {
		t.Errorf("finding 0 tool = %q, want fake", f0.Tool)
	}
	if f0.Title != "off-by-one" || f0.Confidence != 0.82 {
		t.Errorf("finding 0 title/conf = %q %v", f0.Title, f0.Confidence)
	}
	if f0.Fingerprint != wantFP0 {
		t.Errorf("finding 0 fingerprint = %s, want %s", f0.Fingerprint, wantFP0)
	}
	if f0.Verified {
		t.Error("finding 0 Verified = true, T14 must not verify")
	}
	if f1.Path != wipePath || f1.Line != 13 || f1.Severity != model.SeverityMinor {
		t.Errorf("finding 1 = %s:%d %s", f1.Path, f1.Line, f1.Severity)
	}
	if f1.Fingerprint != wantFP1 {
		t.Errorf("finding 1 fingerprint = %s, want %s", f1.Fingerprint, wantFP1)
	}
	if st.ReviewRun == nil || len(st.ReviewRun.Records) != 1 {
		t.Fatalf("records = %v", st.ReviewRun)
	}
	rec := st.ReviewRun.Records[0]
	if rec.Outcome != OutcomeOK || rec.Findings != 2 || !rec.Ran {
		t.Errorf("record = %+v, want ok/2/ran", rec)
	}
}

func TestReviewEmptyFindingsIsSuccess(t *testing.T) {
	fake := llm.NewFake(map[string]string{"review": `{"findings":[]}`})
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	if err := runReview(t, ReviewOptions{Client: fake, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Errorf("findings = %d, want 0", len(st.LLM))
	}
	rec := st.ReviewRun.Records[0]
	if rec.Outcome != OutcomeOK {
		t.Errorf("outcome = %q, want ok (empty list is success)", rec.Outcome)
	}
	if rec.Findings != 0 || !rec.Ran {
		t.Errorf("record findings/ran = %d %v", rec.Findings, rec.Ran)
	}
	if rec.DroppedFindings != 0 {
		t.Errorf("DroppedFindings = %d, want 0", rec.DroppedFindings)
	}
	if st.ReviewRun.Degraded {
		t.Error("Degraded = true on a quiet empty success")
	}
	if !containsNote(st, "review: 1 of 1 planned passes completed (0 failed, 0 dropped)") {
		t.Errorf("notes = %v", st.Notes)
	}
}

func TestReviewSchemaInvalidDoesNotAbortOthers(t *testing.T) {
	client := &scriptedLLM{fn: func(_ context.Context, req llm.Request) (llm.Response, error) {
		if strings.Contains(req.User, "bad.go") {
			return llm.Response{}, &llm.SchemaError{Path: "$.findings", Detail: "missing"}
		}
		return llm.Response{Text: `{"findings":[]}`, Model: "fake", Attempts: 1, Tier: llm.TierJSONSchema}, nil
	}}
	st := twoFileState("bad.go", "ok.go")
	if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Errorf("findings = %d, want 0", len(st.LLM))
	}
	if len(st.ReviewRun.Records) != 2 {
		t.Fatalf("records = %d, want 2", len(st.ReviewRun.Records))
	}
	if st.ReviewRun.Records[0].Pass.Ref.Path != "bad.go" || st.ReviewRun.Records[0].Outcome != OutcomeSchemaInvalid {
		t.Errorf("record 0 = %+v, want bad.go schema_invalid", st.ReviewRun.Records[0])
	}
	if st.ReviewRun.Records[1].Pass.Ref.Path != "ok.go" || st.ReviewRun.Records[1].Outcome != OutcomeOK {
		t.Errorf("record 1 = %+v, want ok.go ok", st.ReviewRun.Records[1])
	}
}

func TestReviewTimeoutIsolatedFromSuccess(t *testing.T) {
	timeout := config.Duration(40 * time.Millisecond)
	review := testReview()
	review.Executor.PassTimeout = &timeout
	n := 2
	review.Executor.MaxConcurrency = &n
	client := &scriptedLLM{fn: func(ctx context.Context, req llm.Request) (llm.Response, error) {
		if strings.Contains(req.User, "slow.go") {
			<-ctx.Done()
			return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
		}
		return llm.Response{Text: `{"findings":[]}`, Model: "fake", Attempts: 1, Tier: llm.TierJSONSchema}, nil
	}}
	st := twoFileState("slow.go", "fast.go")
	if err := runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.ReviewRun.Records[0].Outcome != OutcomeTimeout {
		t.Errorf("slow outcome = %q, want timeout", st.ReviewRun.Records[0].Outcome)
	}
	if st.ReviewRun.Records[1].Outcome != OutcomeOK {
		t.Errorf("fast outcome = %q, want ok", st.ReviewRun.Records[1].Outcome)
	}
}

func TestReviewPanicIsolatedAndRecorded(t *testing.T) {
	client := &scriptedLLM{fn: func(_ context.Context, req llm.Request) (llm.Response, error) {
		if strings.Contains(req.User, "boom.go") {
			panic("pathological model output")
		}
		return llm.Response{Text: `{"findings":[]}`, Model: "fake", Attempts: 1, Tier: llm.TierJSONSchema}, nil
	}}
	st := twoFileState("boom.go", "ok.go")
	if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.ReviewRun.Records[0].Outcome != OutcomePanic {
		t.Errorf("boom outcome = %q, want panic", st.ReviewRun.Records[0].Outcome)
	}
	if !strings.Contains(st.ReviewRun.Records[0].Reason, "pathological model output") {
		t.Errorf("panic reason = %q", st.ReviewRun.Records[0].Reason)
	}
	if st.ReviewRun.Records[1].Outcome != OutcomeOK {
		t.Errorf("ok outcome = %q, want ok", st.ReviewRun.Records[1].Outcome)
	}
}

func TestReviewAllPassesFailStillReturnsRecord(t *testing.T) {
	client := &scriptedLLM{fn: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.HTTPError{StatusCode: 503, Excerpt: "down"}
	}}
	st := twoFileState("a.go", "b.go")
	err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st)
	if err != nil {
		t.Fatalf("Run returned error %v; a fully-failed run must return the record, not an error", err)
	}
	if len(st.LLM) != 0 {
		t.Errorf("findings = %d, want 0", len(st.LLM))
	}
	if st.ReviewRun == nil || len(st.ReviewRun.Records) != 2 {
		t.Fatalf("records = %v", st.ReviewRun)
	}
	if !st.ReviewRun.Degraded {
		t.Fatal("Degraded = false; a fully-failed run must be structurally degraded")
	}
	for i, rec := range st.ReviewRun.Records {
		if rec.Outcome != OutcomeError || !rec.Ran {
			t.Errorf("record[%d] = %+v, want error/ran", i, rec)
		}
	}
	if !containsNote(st, "review: 0 of 2 planned passes completed (2 failed, 0 dropped)") {
		t.Errorf("operator note missing; notes = %v", st.Notes)
	}
	if !containsNote(st, "review pass a.go correctness error: llm: HTTP 503: down") {
		t.Errorf("a.go failure reason missing; notes = %v", st.Notes)
	}
	if !containsNote(st, "review pass b.go correctness error: llm: HTTP 503: down") {
		t.Errorf("b.go failure reason missing; notes = %v", st.Notes)
	}
}

func TestReviewClampsSeverityToPackCeiling(t *testing.T) {
	body := findingsBody(findingJSON("crev.correctness.x", "too high", "blocker", 0.9, wipePath, 12, 12, wipeLine))
	client := &scriptedLLM{fn: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{Text: body, Model: "raw", Attempts: 1, Tier: llm.TierExtract}, nil
	}}
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("findings = %d, want 1", len(st.LLM))
	}
	if st.LLM[0].Severity != model.SeverityMajor {
		t.Errorf("severity = %s, want major (correctness cap)", st.LLM[0].Severity)
	}
	if st.LLM[0].Confidence != 0.9 {
		t.Errorf("confidence = %v, want 0.9 unchanged", st.LLM[0].Confidence)
	}
}

func TestReviewUnparseableSeverityIsVisible(t *testing.T) {
	t.Run("invented label drops the finding and is not ok", func(t *testing.T) {
		body := findingsBody(findingJSON("crev.correctness.x", "too high", "high", 0.9, wipePath, 12, 12, wipeLine))
		client := &scriptedLLM{fn: func(context.Context, llm.Request) (llm.Response, error) {
			return llm.Response{Text: body, Model: "raw", Attempts: 1, Tier: llm.TierExtract}, nil
		}}
		st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
		if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(st.LLM) != 0 {
			t.Fatalf("findings = %d, want 0 (unparsed severity must not become a finding)", len(st.LLM))
		}
		if st.ReviewRun == nil || len(st.ReviewRun.Records) != 1 {
			t.Fatalf("records = %v", st.ReviewRun)
		}
		rec := st.ReviewRun.Records[0]
		if rec.Outcome == OutcomeOK {
			t.Fatal("outcome = ok; a dropped finding must not look like a clean empty review")
		}
		if rec.Outcome != OutcomeSchemaInvalid {
			t.Errorf("outcome = %q, want schema_invalid", rec.Outcome)
		}
		if rec.DroppedFindings != 1 {
			t.Errorf("DroppedFindings = %d, want 1", rec.DroppedFindings)
		}
		if rec.Findings != 0 {
			t.Errorf("Findings = %d, want 0", rec.Findings)
		}
		if !st.ReviewRun.Degraded {
			t.Error("Degraded = false; discarded model output must be visible on the run")
		}
		if !strings.Contains(rec.Reason, "severity unparsed") {
			t.Errorf("reason = %q, want severity unparsed", rec.Reason)
		}
		if containsNote(st, "review: 1 of 1 planned passes completed (0 failed, 0 dropped)") {
			t.Errorf("quiet-success note on a drop; notes = %v", st.Notes)
		}
		if !containsNote(st, "review: 0 of 1 planned passes completed (1 failed, 0 dropped)") {
			t.Errorf("failed-pass note missing; notes = %v", st.Notes)
		}
	})
	t.Run("valid finding kept next to an unparsed drop", func(t *testing.T) {
		body := findingsBody(
			findingJSON("crev.correctness.ok", "real bug", "major", 0.8, wipePath, 12, 12, wipeLine),
			findingJSON("crev.correctness.x", "too high", "high", 0.9, wipePath, 13, 13, wipeBody),
		)
		client := &scriptedLLM{fn: func(context.Context, llm.Request) (llm.Response, error) {
			return llm.Response{Text: body, Model: "raw", Attempts: 1, Tier: llm.TierExtract}, nil
		}}
		st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
		if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(st.LLM) != 1 {
			t.Fatalf("findings = %d, want 1 (keep the parsed finding)", len(st.LLM))
		}
		if st.LLM[0].Severity != model.SeverityMajor || st.LLM[0].Title != "real bug" {
			t.Errorf("kept finding = %+v", st.LLM[0])
		}
		rec := st.ReviewRun.Records[0]
		if rec.Outcome != OutcomeSchemaInvalid {
			t.Errorf("outcome = %q, want schema_invalid", rec.Outcome)
		}
		if rec.DroppedFindings != 1 || rec.Findings != 1 {
			t.Errorf("Findings/DroppedFindings = %d/%d, want 1/1", rec.Findings, rec.DroppedFindings)
		}
		if !st.ReviewRun.Degraded {
			t.Error("Degraded = false")
		}
	})
}

func TestReviewMarksNonFreshContextWithoutChangingConfidence(t *testing.T) {
	body := findingsBody(findingJSON("crev.correctness.x", "bug", "major", 0.91, wipePath, 12, 12, wipeLine))
	fake := llm.NewFake(map[string]string{"review": body})
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	st.Plan.Hunks[0].ContextFreshness = revctx.FreshnessStale
	ref := st.Plan.Hunks[0].Ref
	packs := map[HunkRef]revctx.Pack{
		ref: {Freshness: revctx.FreshnessStale, Items: []revctx.Item{{
			Kind: revctx.KindDefinitions, Path: wipePath, Content: "func Wipe() {}",
		}}},
	}
	if err := runReview(t, ReviewOptions{Client: fake, Review: testReview(), MaxTokens: 2000, Packs: packs}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("findings = %d, want 1", len(st.LLM))
	}
	if st.LLM[0].Confidence != 0.91 {
		t.Errorf("confidence = %v, want 0.91 (must not cap or inflate)", st.LLM[0].Confidence)
	}
	if st.LLM[0].ContextFreshness != string(revctx.FreshnessStale) {
		t.Errorf("finding freshness = %q, want stale", st.LLM[0].ContextFreshness)
	}
	if st.ReviewRun.Records[0].ContextFreshness != revctx.FreshnessStale {
		t.Errorf("record freshness = %q, want stale", st.ReviewRun.Records[0].ContextFreshness)
	}
}

func TestReviewRecordsUnconstrainedFallback(t *testing.T) {
	body := findingsBody(findingJSON("crev.correctness.x", "bug", "minor", 0.5, wipePath, 12, 12, wipeLine))
	client := &scriptedLLM{fn: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{
			Text:     body,
			Model:    "fake",
			Attempts: 2,
			Tier:     llm.TierExtract,
			Usage:    llm.Usage{PromptTokens: 10, CompletionTokens: 4, TotalTokens: 14, Present: true, CompletionsByTier: [4]int{0, 0, 0, 1}},
		}, nil
	}}
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	if err := runReview(t, ReviewOptions{Client: client, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	rec := st.ReviewRun.Records[0]
	if !rec.Unconstrained {
		t.Error("Unconstrained = false, want true for TierExtract")
	}
	if rec.Tier != llm.TierExtract {
		t.Errorf("tier = %v, want extract", rec.Tier)
	}
	if rec.Usage.TotalTokens != 14 {
		t.Errorf("usage total = %d, want 14", rec.Usage.TotalTokens)
	}
}

func TestReviewOutputDeterministicUnderReorderedCompletion(t *testing.T) {
	n := 2
	review := testReview()
	review.Executor.MaxConcurrency = &n

	type mode int
	const (
		aWaitsB mode = iota
		bWaitsA
		randomDelay
	)
	runWith := func(m mode) []byte {
		var gate sync.WaitGroup
		if m == aWaitsB || m == bWaitsA {
			gate.Add(1)
		}
		client := &scriptedLLM{fn: func(_ context.Context, req llm.Request) (llm.Response, error) {
			isA := strings.Contains(req.User, "a.go")
			switch m {
			case aWaitsB:
				if isA {
					gate.Wait()
				} else {
					defer gate.Done()
				}
			case bWaitsA:
				if !isA {
					gate.Wait()
				} else {
					defer gate.Done()
				}
			case randomDelay:
				time.Sleep(time.Duration(rand.IntN(40)) * time.Millisecond)
			}
			if isA {
				obj := findingJSON("crev.correctness.a", "a-bug", "major", 0.8, "a.go", 1, 1, "x := 1")
				return llm.Response{Text: findingsBody(obj), Model: "fake", Tier: llm.TierJSONSchema}, nil
			}
			obj := findingJSON("crev.correctness.b", "b-bug", "minor", 0.6, "b.go", 1, 1, "y := 2")
			return llm.Response{Text: findingsBody(obj), Model: "fake", Tier: llm.TierJSONSchema}, nil
		}}
		st := twoFileState("a.go", "b.go")
		if err := runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		return encodeReview(t, st)
	}

	aWait1 := runWith(aWaitsB)
	aWait2 := runWith(aWaitsB)
	bWait := runWith(bWaitsA)
	delay1 := runWith(randomDelay)
	delay2 := runWith(randomDelay)
	for _, pair := range []struct {
		name string
		a, b []byte
	}{
		{"a-waits-b repeated", aWait1, aWait2},
		{"reverse b-waits-a", aWait1, bWait},
		{"random delay vs a-waits-b", aWait1, delay1},
		{"random delay repeated", delay1, delay2},
	} {
		if !bytes.Equal(pair.a, pair.b) {
			t.Fatalf("%s produced different JSON of findings/records/notes\nA=%s\nB=%s", pair.name, pair.a, pair.b)
		}
	}
	var snap struct {
		LLM   []model.Finding
		Run   *ReviewRun
		Notes []string
	}
	if err := json.Unmarshal(aWait1, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.LLM) != 2 || snap.LLM[0].Path != "a.go" || snap.LLM[1].Path != "b.go" {
		t.Errorf("finding order = %v, want a.go then b.go", pathsOf(snap.LLM))
	}
	if snap.LLM[0].Fingerprint == "" || snap.LLM[1].Fingerprint == "" {
		t.Error("fingerprints missing from deterministic snapshot")
	}
	if snap.Run.Records[0].Pass.Ref.Path != "a.go" || snap.Run.Records[1].Pass.Ref.Path != "b.go" {
		t.Errorf("record order = %s,%s", snap.Run.Records[0].Pass.Ref.Path, snap.Run.Records[1].Pass.Ref.Path)
	}
}

func TestReviewConcurrencyBoundIsAsserted(t *testing.T) {
	const bound = 2
	const jobs = 6
	review := testReview()
	n := bound
	review.Executor.MaxConcurrency = &n

	t.Run("blocking", func(t *testing.T) {
		var inflight inflightCounter
		started := make(chan struct{}, jobs)
		release := make(chan struct{})
		client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
			inflight.enter()
			defer inflight.leave()
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return llm.Response{Text: `{"findings":[]}`, Model: "fake", Tier: llm.TierJSONSchema}, nil
		}}
		st := nFileState(jobs)
		done := make(chan error, 1)
		go func() {
			done <- runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st)
		}()
		for i := 0; i < bound; i++ {
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for in-flight workers")
			}
		}
		select {
		case <-started:
			t.Fatal("a third pass started while the bound is 2")
		case <-time.After(50 * time.Millisecond):
		}
		if got := inflight.peak(); got != bound {
			t.Errorf("blocking max in-flight = %d, want %d", got, bound)
		}
		close(release)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not finish")
		}
		if len(st.ReviewRun.Records) != jobs {
			t.Fatalf("records = %d, want %d (slot leak would deadlock Wait)", len(st.ReviewRun.Records), jobs)
		}
		t.Logf("peak in-flight blocking=%d bound=%d", inflight.peak(), bound)
	})

	t.Run("fail-fast", func(t *testing.T) {
		peak, st := runConcurrencyPath(t, review, jobs, func(ctx context.Context, inflight *inflightCounter) (llm.Response, error) {
			inflight.enter()
			defer inflight.leave()
			time.Sleep(30 * time.Millisecond)
			return llm.Response{}, &llm.HTTPError{StatusCode: 503, Excerpt: "down"}
		})
		if peak > bound {
			t.Errorf("fail-fast max in-flight = %d, exceeds bound %d", peak, bound)
		}
		if st.ReviewRun == nil || len(st.ReviewRun.Records) != jobs {
			t.Fatalf("fail-fast records = %v, want %d", st.ReviewRun, jobs)
		}
		t.Logf("peak in-flight fail-fast=%d bound=%d", peak, bound)
	})

	t.Run("panic", func(t *testing.T) {
		peak, st := runConcurrencyPath(t, review, jobs, func(ctx context.Context, inflight *inflightCounter) (llm.Response, error) {
			inflight.enter()
			defer inflight.leave()
			time.Sleep(30 * time.Millisecond)
			panic("pathological model output")
		})
		if peak > bound {
			t.Errorf("panic max in-flight = %d, exceeds bound %d", peak, bound)
		}
		if st.ReviewRun == nil || len(st.ReviewRun.Records) != jobs {
			t.Fatalf("panic records = %v, want %d (slot leak would deadlock Wait)", st.ReviewRun, jobs)
		}
		for i, rec := range st.ReviewRun.Records {
			if rec.Outcome != OutcomePanic {
				t.Errorf("record[%d] outcome = %q, want panic", i, rec.Outcome)
			}
		}
		t.Logf("peak in-flight panic=%d bound=%d", peak, bound)
	})

	t.Run("cancel", func(t *testing.T) {
		var inflight inflightCounter
		started := make(chan struct{}, jobs)
		client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
			inflight.enter()
			defer inflight.leave()
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
		}}
		st := nFileState(jobs)
		opts := ReviewOptions{Client: client, Registry: testRegistry(t), Review: review, MaxTokens: 2000, Log: slog.New(slog.DiscardHandler)}
		r := NewReview(opts)
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- r.Run(ctx, st) }()
		for i := 0; i < bound; i++ {
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for in-flight workers")
			}
		}
		cancel()
		select {
		case err := <-errCh:
			if err == nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("Run error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
		peak := inflight.peak()
		if peak > bound {
			t.Errorf("cancel max in-flight = %d, exceeds bound %d", peak, bound)
		}
		if st.ReviewRun == nil || len(st.ReviewRun.Records) != jobs {
			t.Fatalf("cancel records = %v, want %d", st.ReviewRun, jobs)
		}
		t.Logf("peak in-flight cancel=%d bound=%d", peak, bound)
	})
}

type inflightCounter struct {
	mu       sync.Mutex
	cur, max int
}

func (c *inflightCounter) enter() {
	c.mu.Lock()
	c.cur++
	if c.cur > c.max {
		c.max = c.cur
	}
	c.mu.Unlock()
}

func (c *inflightCounter) leave() {
	c.mu.Lock()
	c.cur--
	c.mu.Unlock()
}

func (c *inflightCounter) peak() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.max
}

func runConcurrencyPath(t *testing.T, review config.Review, jobs int, fn func(context.Context, *inflightCounter) (llm.Response, error)) (int, *State) {
	t.Helper()
	var inflight inflightCounter
	client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		return fn(ctx, &inflight)
	}}
	st := nFileState(jobs)
	if err := runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return inflight.peak(), st
}

func TestReviewCallerCancelMidRun(t *testing.T) {
	started := make(chan struct{}, 1)
	client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
	}}
	n := 1
	review := testReview()
	review.Executor.MaxConcurrency = &n
	st := twoFileState("a.go", "b.go")
	opts := ReviewOptions{Client: client, Registry: testRegistry(t), Review: review, MaxTokens: 2000, Log: slog.New(slog.DiscardHandler)}
	r := NewReview(opts)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- r.Run(ctx, st) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("pass did not start")
	}
	cancel()
	select {
	case err := <-errCh:
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if st.ReviewRun == nil || len(st.ReviewRun.Records) != 2 {
		t.Fatalf("cancel must still write the record; got %v", st.ReviewRun)
	}
	for i, rec := range st.ReviewRun.Records {
		if rec.Outcome != OutcomeCancelled {
			t.Errorf("record[%d] outcome = %q, want cancelled", i, rec.Outcome)
		}
	}
}

func TestReviewDroppedPassesAppearOnRunRecord(t *testing.T) {
	fake := llm.NewFake(map[string]string{"review": `{"findings":[]}`})
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	dropped := Pass{
		Ref:    st.Plan.Hunks[0].Ref,
		Class:  rules.ClassPerformance,
		PackID: "performance",
	}
	st.Plan.Dropped = []DroppedPass{{
		Pass:   dropped,
		Reason: ReasonBudgetDropped,
		Rank:   RankKey{Path: wipePath, Class: "performance", ClassWeight: 20},
	}}
	st.Plan.Degraded = true
	if err := runReview(t, ReviewOptions{Client: fake, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !st.ReviewRun.Degraded {
		t.Error("ReviewRun.Degraded = false, want true (plan was degraded)")
	}
	if len(st.ReviewRun.Records) != 2 {
		t.Fatalf("records = %d, want 2 (executed + dropped)", len(st.ReviewRun.Records))
	}
	last := st.ReviewRun.Records[1]
	if last.Outcome != OutcomeDropped || last.Ran {
		t.Errorf("dropped record = %+v", last)
	}
	if last.Pass.Class != rules.ClassPerformance {
		t.Errorf("dropped class = %s", last.Pass.Class)
	}
	if !containsNote(st, "review: 1 of 1 planned passes completed (0 failed, 1 dropped)") {
		t.Errorf("notes = %v", st.Notes)
	}
}

func TestReviewCallerDeadlineIsTimeout(t *testing.T) {
	client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		<-ctx.Done()
		return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
	}}
	n := 2
	review := testReview()
	review.Executor.MaxConcurrency = &n
	st := twoFileState("a.go", "b.go")
	opts := ReviewOptions{Client: client, Registry: testRegistry(t), Review: review, MaxTokens: 2000, Log: slog.New(slog.DiscardHandler)}
	r := NewReview(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := r.Run(ctx, st)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want context.DeadlineExceeded", err)
	}
	if st.ReviewRun == nil || len(st.ReviewRun.Records) != 2 {
		t.Fatalf("records = %v", st.ReviewRun)
	}
	for i, rec := range st.ReviewRun.Records {
		if rec.Outcome != OutcomeTimeout {
			t.Errorf("record[%d] outcome = %q, want timeout (caller deadline is not error or cancelled)", i, rec.Outcome)
		}
	}
}

func TestReviewEnclosingFromDisk(t *testing.T) {
	root := t.TempDir()
	rel := filepath.FromSlash("pkg/f.go")
	src := "package pkg\n\nfunc Wipe(xs []int) {\n\tfor i := 0; i <= len(xs); i++ {\n\t\txs[i] = 0\n\t}\n}\n"
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(abs, []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	parser := lang.NewParser()
	t.Cleanup(parser.Close)
	var user string
	client := &scriptedLLM{fn: func(_ context.Context, req llm.Request) (llm.Response, error) {
		user = req.User
		return llm.Response{Text: `{"findings":[]}`, Model: "fake", Tier: llm.TierJSONSchema}, nil
	}}
	hunk := model.Hunk{
		NewStart: 4,
		NewCount: 2,
		Lines: []model.Line{
			{Kind: model.LineAdded, NewLine: 4, Text: "\tfor i := 0; i <= len(xs); i++ {"},
			{Kind: model.LineAdded, NewLine: 5, Text: "\t\txs[i] = 0"},
		},
	}
	st := newReviewState("pkg/f.go", hunk, []Pass{correctnessPass("pkg/f.go")})
	st.Change.RepoRoot = root
	if err := runReview(t, ReviewOptions{Client: client, Parser: parser, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if user == "" {
		t.Fatal("completer was not called")
	}
	if !strings.Contains(user, "func Wipe(xs []int)") {
		t.Errorf("user prompt missing enclosing function from disk:\n%s", user)
	}
	if strings.Contains(user, "(not provided)") {
		t.Errorf("enclosing section says not provided:\n%s", user)
	}
}

func TestReviewMissingEnclosingFileIsNotError(t *testing.T) {
	parser := lang.NewParser()
	t.Cleanup(parser.Close)
	fake := llm.NewFake(map[string]string{"review": `{"findings":[]}`})
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	st.Change.RepoRoot = t.TempDir()
	if err := runReview(t, ReviewOptions{Client: fake, Parser: parser, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("missing file must not fail the pass: %v", err)
	}
	if st.ReviewRun.Records[0].Outcome != OutcomeOK {
		t.Errorf("outcome = %q, want ok", st.ReviewRun.Records[0].Outcome)
	}
}

func TestReviewMixedFetchFreshnessIsWorstOf(t *testing.T) {
	fake := llm.NewFake(map[string]string{"review": `{"findings":[]}`})
	prov := &stubProvider{byKind: map[revctx.Kind]revctx.Pack{
		revctx.KindDefinitions: {Freshness: revctx.FreshnessFresh},
		revctx.KindCallers:     {Freshness: revctx.FreshnessStale},
		revctx.KindAPIContract: {Freshness: revctx.FreshnessStale},
	}}
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: wipePath, Language: model.LangGo}
	st := newReviewState(wipePath, wipeHunk(), []Pass{
		{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"},
		{Ref: ref, Class: rules.ClassAPIContract, PackID: "api_contract"},
	})
	if err := runReview(t, ReviewOptions{Client: fake, Provider: prov, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.ReviewRun.Records) != 2 {
		t.Fatalf("records = %d, want 2", len(st.ReviewRun.Records))
	}
	for i, rec := range st.ReviewRun.Records {
		if rec.ContextFreshness != revctx.FreshnessStale {
			t.Errorf("record[%d] freshness = %q, want stale (worst-of mixed kinds)", i, rec.ContextFreshness)
		}
	}
}

func TestReviewFetchesContextOncePerHunk(t *testing.T) {
	fake := llm.NewFake(map[string]string{"review": `{"findings":[]}`})
	prov := &stubProvider{pack: revctx.Pack{Freshness: revctx.FreshnessFresh}}
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: wipePath, Language: model.LangGo}
	st := newReviewState(wipePath, wipeHunk(), []Pass{
		{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"},
		{Ref: ref, Class: rules.ClassConcurrency, PackID: "concurrency.go"},
	})
	if err := runReview(t, ReviewOptions{Client: fake, Provider: prov, Review: testReview(), MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	prov.mu.Lock()
	n := prov.n
	prov.mu.Unlock()
	if n != 1 {
		t.Errorf("Fetch calls = %d, want 1 (once per hunk, not per pass)", n)
	}
}

func twoFileState(a, b string) *State {
	hunkA := model.Hunk{NewStart: 1, NewCount: 1, Lines: []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: "x := 1"}}}
	hunkB := model.Hunk{NewStart: 1, NewCount: 1, Lines: []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: "y := 2"}}}
	refA := HunkRef{FileIndex: 0, HunkIndex: 0, Path: a, Language: model.LangGo}
	refB := HunkRef{FileIndex: 1, HunkIndex: 0, Path: b, Language: model.LangGo}
	return &State{
		Change: &model.ChangeSet{
			Title: "two",
			Files: []model.FileChange{
				{OldPath: a, NewPath: a, Kind: model.ChangeModified, Language: model.LangGo, Hunks: []model.Hunk{hunkA}},
				{OldPath: b, NewPath: b, Kind: model.ChangeModified, Language: model.LangGo, Hunks: []model.Hunk{hunkB}},
			},
		},
		Plan: &Plan{Hunks: []HunkPlan{
			{Ref: refA, Passes: []Pass{{Ref: refA, Class: rules.ClassCorrectness, PackID: "correctness"}}},
			{Ref: refB, Passes: []Pass{{Ref: refB, Class: rules.ClassCorrectness, PackID: "correctness"}}},
		}},
	}
}

func nFileState(n int) *State {
	st := &State{Change: &model.ChangeSet{Title: "n"}, Plan: &Plan{}}
	for i := 0; i < n; i++ {
		path := fmt.Sprintf("f%d.go", i)
		hunk := model.Hunk{NewStart: 1, NewCount: 1, Lines: []model.Line{{Kind: model.LineAdded, NewLine: 1, Text: "x := 1"}}}
		ref := HunkRef{FileIndex: i, HunkIndex: 0, Path: path, Language: model.LangGo}
		st.Change.Files = append(st.Change.Files, model.FileChange{
			OldPath: path, NewPath: path, Kind: model.ChangeModified, Language: model.LangGo, Hunks: []model.Hunk{hunk},
		})
		st.Plan.Hunks = append(st.Plan.Hunks, HunkPlan{
			Ref: ref, Passes: []Pass{{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"}},
		})
	}
	return st
}

func encodeReview(t *testing.T, st *State) []byte {
	t.Helper()
	type snap struct {
		LLM   []model.Finding
		Run   *ReviewRun
		Notes []string
	}
	b, err := json.Marshal(snap{LLM: st.LLM, Run: st.ReviewRun, Notes: st.Notes})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func containsNote(st *State, want string) bool {
	for _, n := range st.Notes {
		if n == want {
			return true
		}
	}
	if st.ReviewRun != nil {
		for _, n := range st.ReviewRun.Notes {
			if n == want {
				return true
			}
		}
	}
	return false
}

func TestReviewRunAppendsPriorStageRecords(t *testing.T) {
	body := findingsBody(
		findingJSON("crev.correctness.off-by-one", "off-by-one", "major", 0.82, wipePath, 12, 12, wipeLine),
	)
	fake := llm.NewFake(map[string]string{"review": body})
	review := testReview()
	st := newReviewState(wipePath, wipeHunk(), []Pass{correctnessPass(wipePath)})
	st.LLM = []model.Finding{{RuleID: "crev.architecture.api-break", Title: "prior architecture", Path: "cmd/app/main.go"}}
	st.ReviewRun = &ReviewRun{
		Records: []PassRecord{{
			Pass:    Pass{PackID: "architecture", Class: rules.ClassArchitecture},
			Outcome: OutcomeOK,
			Ran:     true,
		}},
		Usage: llm.Usage{PromptTokens: 11},
	}
	if err := runReview(t, ReviewOptions{Client: fake, Review: review, MaxTokens: 2000}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.ReviewRun == nil {
		t.Fatal("ReviewRun is nil")
	}
	var sawArch, sawReview bool
	for _, rec := range st.ReviewRun.Records {
		if rec.Pass.PackID == "architecture" {
			sawArch = true
		}
		if rec.Pass.PackID == "correctness" {
			sawReview = true
		}
	}
	if !sawArch || !sawReview {
		t.Fatalf("records missing a stage: %+v", st.ReviewRun.Records)
	}
	if st.ReviewRun.Usage.PromptTokens < 11 {
		t.Errorf("prior-stage usage was replaced: %+v", st.ReviewRun.Usage)
	}
	var sawPrior bool
	for _, f := range st.LLM {
		if f.Title == "prior architecture" {
			sawPrior = true
		}
	}
	if !sawPrior {
		t.Error("review replaced architecture findings")
	}
}

func pathsOf(fs []model.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Path
	}
	return out
}
