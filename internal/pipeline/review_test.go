package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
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
	mu    sync.Mutex
	n     int
	kinds []revctx.Kind
	pack  revctx.Pack
}

func (s *stubProvider) Name() string { return "stub" }
func (s *stubProvider) Close() error { return nil }
func (s *stubProvider) Fetch(_ context.Context, req revctx.Request) (revctx.Pack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	s.kinds = append(s.kinds, req.Kind)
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
	for i, rec := range st.ReviewRun.Records {
		if rec.Outcome != OutcomeError || !rec.Ran {
			t.Errorf("record[%d] = %+v, want error/ran", i, rec)
		}
	}
	if !containsNote(st, "review: 0 of 2 planned passes completed (2 failed, 0 dropped)") {
		t.Errorf("operator note missing; notes = %v", st.Notes)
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
	var bDone sync.WaitGroup
	bDone.Add(1)
	client := &scriptedLLM{fn: func(_ context.Context, req llm.Request) (llm.Response, error) {
		if strings.Contains(req.User, "a.go") {
			bDone.Wait()
			obj := findingJSON("crev.correctness.a", "a-bug", "major", 0.8, "a.go", 1, 1, "x := 1")
			return llm.Response{Text: findingsBody(obj), Model: "fake", Tier: llm.TierJSONSchema}, nil
		}
		defer bDone.Done()
		obj := findingJSON("crev.correctness.b", "b-bug", "minor", 0.6, "b.go", 1, 1, "y := 2")
		return llm.Response{Text: findingsBody(obj), Model: "fake", Tier: llm.TierJSONSchema}, nil
	}}
	n := 2
	review := testReview()
	review.Executor.MaxConcurrency = &n
	runOnce := func() []byte {
		st := twoFileState("a.go", "b.go")
		if err := runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		return encodeReview(t, st)
	}
	first := runOnce()
	bDone.Add(1)
	second := runOnce()
	if !bytes.Equal(first, second) {
		t.Fatalf("reordered completions produced different output\nA=%s\nB=%s", first, second)
	}
	var snap struct {
		LLM []model.Finding
		Run *ReviewRun
	}
	if err := json.Unmarshal(first, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.LLM) != 2 || snap.LLM[0].Path != "a.go" || snap.LLM[1].Path != "b.go" {
		t.Errorf("finding order = %v, want a.go then b.go", pathsOf(snap.LLM))
	}
	if snap.Run.Records[0].Pass.Ref.Path != "a.go" || snap.Run.Records[1].Pass.Ref.Path != "b.go" {
		t.Errorf("record order = %s,%s", snap.Run.Records[0].Pass.Ref.Path, snap.Run.Records[1].Pass.Ref.Path)
	}
}

func TestReviewConcurrencyBoundIsAsserted(t *testing.T) {
	n := 2
	review := testReview()
	review.Executor.MaxConcurrency = &n
	var mu sync.Mutex
	cur, max := 0, 0
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	client := &scriptedLLM{fn: func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		mu.Lock()
		cur++
		if cur > max {
			max = cur
		}
		mu.Unlock()
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		mu.Lock()
		cur--
		mu.Unlock()
		return llm.Response{Text: `{"findings":[]}`, Model: "fake", Tier: llm.TierJSONSchema}, nil
	}}
	st := nFileState(4)
	done := make(chan error, 1)
	go func() {
		done <- runReview(t, ReviewOptions{Client: client, Review: review, MaxTokens: 2000}, st)
	}()
	for i := 0; i < n; i++ {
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
	mu.Lock()
	gotMax := max
	mu.Unlock()
	if gotMax != 2 {
		t.Errorf("max in-flight = %d, want 2", gotMax)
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
		if rec.Outcome != OutcomeCancelled && rec.Outcome != OutcomeError {
			t.Errorf("record[%d] outcome = %q, want cancelled (or error wrapping cancel)", i, rec.Outcome)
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
		LLM []model.Finding
		Run *ReviewRun
	}
	b, err := json.Marshal(snap{LLM: st.LLM, Run: st.ReviewRun})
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

func pathsOf(fs []model.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Path
	}
	return out
}
