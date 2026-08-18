package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

func TestVerifyGroundedFindingSurvives(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1", len(st.LLM))
	}
	if !st.LLM[0].Verified {
		t.Error("Verified = false")
	}
	if st.LLM[0].Title != f.Title || st.LLM[0].Description != f.Description {
		t.Error("title or description rewritten")
	}
}

func TestVerifyDropsConfidenceBelowFloor(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Confidence = 0.2
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("low-confidence finding survived")
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonConfidenceBelowFloor) {
		t.Errorf("reasons = %v, want confidence_below_floor", rejectionReasons(st, f.RuleID))
	}
}

func TestVerifyNonFreshContextDoesNotPromote(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Confidence = 0.7
	f.ContextFreshness = string(revctx.FreshnessStale)
	st := newVerifyState([]model.Finding{f}, nil)
	st.ReviewRun.Records[0].ContextFreshness = revctx.FreshnessStale
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1 (0.7 is above floor)", len(st.LLM))
	}
	if st.LLM[0].Confidence != 0.7 {
		t.Fatalf("stale context changed confidence from 0.7 to %v", st.LLM[0].Confidence)
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "provenance:not-fresh") {
		t.Errorf("surviving stale finding missing provenance note: %v", st.LLM[0].VerifyNotes)
	}
}

func TestVerifyUnconstrainedUsesStricterFloor(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Confidence = 0.65
	st := newVerifyState([]model.Finding{f}, nil)
	st.ReviewRun.Records[0].Unconstrained = true
	st.ReviewRun.Records[0].Tier = llm.TierExtract
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("unconstrained finding at 0.65 survived default 0.8 floor")
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonConfidenceBelowFloorUnconstrained) {
		t.Errorf("reasons = %v, want confidence_below_floor_unconstrained", rejectionReasons(st, f.RuleID))
	}
}

func TestVerifyUnconstrainedAboveFloorSurvivesWithProvenance(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Confidence = 0.91
	st := newVerifyState([]model.Finding{f}, nil)
	st.ReviewRun.Records[0].Unconstrained = true
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("survivors = %d, want 1", len(st.LLM))
	}
	if st.LLM[0].Confidence != 0.91 {
		t.Errorf("confidence mutated to %v", st.LLM[0].Confidence)
	}
	if !containsNoteFrag(st.LLM[0].VerifyNotes, "provenance:unconstrained") {
		t.Errorf("VerifyNotes = %v, want provenance:unconstrained", st.LLM[0].VerifyNotes)
	}
}

func TestVerifyDedupPrefersAnalyzer(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	an := f
	an.Origin = model.OriginAnalyzer
	an.Category = "analyzer"
	an.Tool = "staticcheck"
	an.RuleID = "SA4006"
	an.Fingerprint = f.Fingerprint
	st := newVerifyState([]model.Finding{f}, []model.Finding{an})
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("LLM restatement survived, survivors = %d", len(st.LLM))
	}
	if len(st.Analyzer) != 1 || st.Analyzer[0].Origin != model.OriginAnalyzer {
		t.Errorf("analyzer finding was not kept: %+v", st.Analyzer)
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonDedupFingerprint) {
		t.Errorf("reasons = %v, want dedup_fingerprint", rejectionReasons(st, f.RuleID))
	}
}

func TestVerifyStageName(t *testing.T) {
	v := NewVerify(VerifyOptions{Log: slog.New(slog.DiscardHandler)})
	if v.Name() != "verify" {
		t.Errorf("Name = %q, want verify", v.Name())
	}
}

func TestVerifyOutputDeterministicUnderReorderedCriticCompletion(t *testing.T) {
	f1 := wipeFinding("off-by-one", 4, wipeL4)
	f1.Path = wipeFile
	f2 := wipeFinding("zero-write", 5, wipeL5)
	body := upheldBody()

	snapshot := func(t *testing.T, delay func(req llm.Request) time.Duration) []byte {
		t.Helper()
		client := &scriptedLLM{fn: func(ctx context.Context, req llm.Request) (llm.Response, error) {
			if d := delay(req); d > 0 {
				select {
				case <-ctx.Done():
					return llm.Response{}, fmt.Errorf("llm: %w", ctx.Err())
				case <-time.After(d):
				}
			}
			return llm.Response{Text: body, Model: "fake", Attempts: 1, Tier: llm.TierJSONSchema}, nil
		}}
		st := newVerifyState([]model.Finding{f1, f2}, nil)
		review := testVerifyReview()
		n := 2
		review.Verify.MaxConcurrency = &n
		if err := runVerify(t, VerifyOptions{Client: client, Files: wipeFiles(), Review: review}, st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		raw, err := json.Marshal(struct {
			LLM    []model.Finding
			Verify *VerifyRun
		}{st.LLM, st.VerifyRun})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	wait4 := func(req llm.Request) time.Duration {
		if strings.Contains(req.User, wipeL4) {
			return 25 * time.Millisecond
		}
		return 0
	}
	wait5 := func(req llm.Request) time.Duration {
		if strings.Contains(req.User, wipeL5) {
			return 25 * time.Millisecond
		}
		return 0
	}
	randDelay := func(llm.Request) time.Duration {
		return time.Duration(rand.IntN(40)) * time.Millisecond
	}

	a := snapshot(t, wait4)
	b := snapshot(t, wait4)
	c := snapshot(t, wait5)
	d := snapshot(t, randDelay)
	e := snapshot(t, randDelay)
	if !bytes.Equal(a, b) {
		t.Fatal("repeated run is not byte-identical")
	}
	if !bytes.Equal(a, c) {
		t.Fatal("reverse completion order changed survivors/rejections")
	}
	if !bytes.Equal(a, d) || !bytes.Equal(a, e) {
		t.Fatal("random critic completion order changed output")
	}
}

func TestHallucinationQuotingRealLineIsStoppedByClaimChecks(t *testing.T) {
	// A determined hallucination: quote a line that exists, claim SQL injection.
	// Grounding cannot stop a quote of real code. Shape A (injection) requires
	// two spans; one real line is not enough.
	fake := fakeCritic(upheldBody())
	f := wipeFinding("sql-injection", 5, wipeL5)
	f.Category = "security"
	f.RuleID = "crev.security.sql-injection"
	f.CWE = "CWE-89"
	st := newVerifyState([]model.Finding{f}, nil)
	st.ReviewRun.Records[0].Pass.Class = rules.ClassSecurity
	st.ReviewRun.Records[0].Pass.PackID = "security"
	st.Plan.Hunks[0].Passes[0].Class = rules.ClassSecurity
	st.Plan.Hunks[0].Passes[0].PackID = "security"
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 0 {
		t.Fatalf("security injection hallucination with one real span survived")
	}
	if !hasReason(rejectionReasons(st, f.RuleID), ReasonTooFewSpans) {
		t.Errorf("reasons = %v, want too_few_spans (grounding shape A)", rejectionReasons(st, f.RuleID))
	}
	if len(fake.Requests) != 0 {
		t.Errorf("critic was called for an ungrounded hallucination")
	}
}

func TestHallucinationCorrectnessQuoteNeedsCritic(t *testing.T) {
	// Same real line, correctness claim. Grounding passes. Only a usable
	// refute drops it. This test documents the residual: an upheld critic
	// lets a plausible-sounding false bug through.
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	st := newVerifyState([]model.Finding{f}, nil)
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: testVerifyReview()}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("correctness quote+upheld did not survive; this is the residual hallucination path")
	}
}

func TestVerifyExplicitZeroConfidenceFloorHonoured(t *testing.T) {
	fake := fakeCritic(upheldBody())
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Confidence = 0
	st := newVerifyState([]model.Finding{f}, nil)
	review := testVerifyReview()
	zero := 0.0
	review.Verify.MinConfidence = &zero
	review.MinConfidence = 0.6
	review.Packs = map[string]config.PackConfig{
		"correctness": {MinConfidence: &zero},
	}
	if err := runVerify(t, VerifyOptions{Client: fake, Files: wipeFiles(), Review: review}, st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(st.LLM) != 1 {
		t.Fatalf("explicit verify min_confidence 0 dropped a 0-confidence finding")
	}
}

func TestCalibrateSeverityRaisesOneRankWhenAnalyzerCorroboratesFresh(t *testing.T) {
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Severity = model.SeverityMinor
	pack := rules.Pack{SeverityCap: model.SeverityMajor, Evidence: correctnessReq()}
	got := CalibrateSeverity(f, pack, true, true, false)
	if got != model.SeverityMajor {
		t.Errorf("calibrated = %s, want major (minor+1)", got)
	}
}

func TestCalibrateSeverityDoesNotRaiseWhenNotFresh(t *testing.T) {
	f := wipeFinding("off-by-one", 5, wipeL5)
	f.Severity = model.SeverityMinor
	pack := rules.Pack{SeverityCap: model.SeverityBlocker, Evidence: correctnessReq()}
	got := CalibrateSeverity(f, pack, true, false, false)
	if got != model.SeverityMinor {
		t.Errorf("non-fresh raised severity to %s", got)
	}
}

var _ = config.Duration(0)
