package pipeline

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
)

func TestCriticRefutesFinding(t *testing.T) {
	fake := fakeCritic(refutedBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("survivors = %d, want 0 after refute", len(st.LLM))
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonCriticRefuted) {
		t.Errorf("rejections = %+v, want critic_refuted", st.VerifyRun)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("critic calls = %d, want 1", len(fake.Requests))
	}
	if fake.Requests[0].Role != "critic" {
		t.Errorf("role = %q, want critic", fake.Requests[0].Role)
	}
}

func TestCriticFailingToRefuteKeepsFinding(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1", len(st.LLM))
	}
	if st.LLM[0].Confidence != 0.82 {
		t.Errorf("confidence changed to %v; upheld must not raise it", st.LLM[0].Confidence)
	}
	if st.LLM[0].Title != f.Title {
		t.Errorf("title rewritten to %q", st.LLM[0].Title)
	}
	if !st.LLM[0].Verified {
		t.Error("Verified = false")
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "critic:upheld") {
		t.Errorf("VerifyNotes = %v, want critic:upheld", st.LLM[0].VerifyNotes)
	}
}

func TestCriticUnusableKeepsFindingAndRecords(t *testing.T) {
	fake := llm.NewFake(map[string]string{"critic": `{"verdict":"upheld"}`})
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("unusable critic dropped the finding; survivors = %d", len(st.LLM))
	}
	if st.VerifyRun == nil || !st.VerifyRun.Degraded {
		t.Error("unusable critic must set VerifyRun.Degraded")
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "critic_unusable") &&
		!hasReason(rejectionReasons(st, f.RuleID), ReasonCriticUnusable) {
		t.Errorf("notes=%v rejections=%+v, want critic_unusable recorded", st.LLM[0].VerifyNotes, st.VerifyRun)
	}
}

func TestCriticUnavailableDegradesVisibly(t *testing.T) {
	fake := llm.NewFake(nil) // no critic role
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("unavailable critic dropped the finding; survivors = %d", len(st.LLM))
	}
	if st.VerifyRun == nil || !st.VerifyRun.Degraded {
		t.Error("unavailable critic must set VerifyRun.Degraded")
	}
	if st.ReviewRun == nil || !st.ReviewRun.Degraded {
		t.Error("unavailable critic must set ReviewRun.Degraded")
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "critic_unavailable") {
		t.Errorf("VerifyNotes = %v, want critic_unavailable", st.LLM[0].VerifyNotes)
	}
}

func TestCriticDisabledMakesNoCall(t *testing.T) {
	fake := llm.NewFake(nil)
	review := testVerifyReview()
	review.CriticEnabled = false
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: review}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("critic calls = %d, want 0 when disabled", len(fake.Requests))
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1", len(st.LLM))
	}
	if st.VerifyRun != nil && st.VerifyRun.Degraded {
		t.Error("disabled critic must not degrade the run")
	}
}

func TestCriticPromptUsesShippedTemplate(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("calls = %d, want 1", len(fake.Requests))
	}
	req := fake.Requests[0]
	if req.Role != "critic" {
		t.Errorf("role = %q", req.Role)
	}
	if !strings.Contains(req.System, "Do not discover new findings") {
		t.Errorf("system prompt missing shipped critic discipline:\n%s", req.System)
	}
	if !strings.Contains(req.User, wipeL5) {
		t.Errorf("user prompt missing evidence snippet")
	}
	if req.Schema == nil || req.Schema.Name != "critic_verdict" {
		t.Errorf("schema = %+v, want critic_verdict", req.Schema)
	}
}

func TestUngroundedFindingNeverCallsCritic(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("ghost", 5, wipeL5)
	f.Path = "nope.go"
	f.Evidence[0].Path = "nope.go"
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("critic calls = %d, want 0 for ungrounded finding", len(fake.Requests))
	}
}

func TestKeepOnUnusableFalseDropsUnusable(t *testing.T) {
	fake := llm.NewFake(map[string]string{"critic": `{"verdict":"upheld"}`})
	review := testVerifyReview()
	keep := false
	review.Verify.KeepOnUnusable = &keep
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: review}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("keep_on_unusable=false left %d survivors", len(st.LLM))
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonCriticUnusable) {
		t.Errorf("rejections = %+v", st.VerifyRun)
	}
}

func TestCriticEchoingRefutationWithoutCounterSpanKeepsFinding(t *testing.T) {
	fake := fakeCritic(`{"verdict":"refuted","reason":"xs[i] = 0 is clearly not a bug, the loop is fine"}`)
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("echoing refute dropped the finding; survivors = %d", len(st.LLM))
	}
	if st.VerifyRun == nil || !st.VerifyRun.Degraded {
		t.Error("unusable echoing refute must set VerifyRun.Degraded")
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "critic_unusable") {
		t.Errorf("VerifyNotes = %v, want critic_unusable", st.LLM[0].VerifyNotes)
	}
}

func TestCriticRefutedStoresCappedReason(t *testing.T) {
	fake := fakeCritic(refutedBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("survivors = %d, want 0", len(st.LLM))
	}
	var got string
	for _, r := range st.VerifyRun.Rejections {
		if hasReason(r.Reasons, ReasonCriticRefuted) {
			got = r.CriticReason
		}
	}
	if got == "" {
		t.Fatal("critic_refuted stored no reason text")
	}
	if !strings.Contains(got, "i <= len(xs)") {
		t.Errorf("stored reason %q missing counter-span", got)
	}
	if strings.Contains(got, "s3cret") {
		t.Error("stored critic reason leaked a secret")
	}
}

func TestCapCriticReasonScrubsSecret(t *testing.T) {
	f := model.Finding{
		Path: "auth.go",
		Evidence: []model.EvidenceSpan{{
			Path:      "auth.go",
			StartLine: 3,
			EndLine:   3,
			Snippet:   `const token = "***"`,
		}},
	}
	hunk := model.Hunk{Lines: []model.Line{
		{Kind: model.LineAdded, NewLine: 3, Text: `const token = "s3cret-value"`},
	}}
	got := capCriticReason(`const token = "s3cret-value" is a placeholder not a live credential`, f, hunk)
	if strings.Contains(got, "s3cret-value") || strings.Contains(got, "s3cret") {
		t.Fatalf("stored reason leaked secret: %q", got)
	}
	if !strings.Contains(got, "***") && !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("stored reason was not redacted: %q", got)
	}
}

func containsNoteFrag(notes []string, frag string) bool {
	for _, n := range notes {
		if strings.Contains(n, frag) {
			return true
		}
	}
	return false
}

func TestCriticUncertainDoesNotChangeConfidence(t *testing.T) {
	fake := fakeCritic(uncertainBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1", len(st.LLM))
	}
	if st.LLM[0].Confidence != 0.82 {
		t.Errorf("uncertain altered confidence to %v", st.LLM[0].Confidence)
	}
}

var _ = config.Review{}
