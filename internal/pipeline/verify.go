package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

type VerifyOptions struct {
	Client    llm.Completer
	Registry  *rules.Registry
	Files     FileReader
	Review    config.Review
	MaxTokens int
	Packs     map[HunkRef]revctx.Pack
	Log       *slog.Logger
	Index     *revctx.Index
}

type Verify struct {
	client    llm.Completer
	reg       *rules.Registry
	files     FileReader
	review    config.Review
	maxTokens int
	packs     map[HunkRef]revctx.Pack
	log       *slog.Logger
	idx       *revctx.Index
}

func NewVerify(opts VerifyOptions) *Verify {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	maxTok := opts.MaxTokens
	if maxTok <= 0 {
		maxTok = 6000
	}
	return &Verify{
		client:    opts.Client,
		reg:       opts.Registry,
		files:     opts.Files,
		review:    opts.Review,
		maxTokens: maxTok,
		packs:     opts.Packs,
		log:       log,
		idx:       opts.Index,
	}
}

func (v *Verify) Name() string { return "verify" }

func (v *Verify) Run(ctx context.Context, st *State) error {
	if v == nil {
		return fmt.Errorf("pipeline: nil verify")
	}
	if st == nil || st.Change == nil {
		return fmt.Errorf("pipeline: nil verify state")
	}
	files := v.files
	if files != nil {
		files = newCachedReader(files)
	}
	candidates := append([]model.Finding(nil), st.LLM...)
	sort.SliceStable(candidates, func(i, j int) bool { return findingLess(candidates[i], candidates[j]) })

	var rejections []Rejection
	grounded := make([]model.Finding, 0, len(candidates))
	for _, f := range candidates {
		pack := v.packFor(st, f)
		req := defaultEvidence()
		if pack != nil {
			req = pack.Evidence
		}
		got := CheckGrounding(f, files, st.Change, req)
		if !got.Grounded {
			rejections = append(rejections, Rejection{Finding: f, Stage: "grounding", Reasons: got.Reasons})
			v.debugReject(f, got.Reasons)
			continue
		}
		if caller := v.checkArchitectureCaller(f, st); !caller.Grounded {
			rejections = append(rejections, Rejection{Finding: f, Stage: "grounding", Reasons: caller.Reasons})
			v.debugReject(f, caller.Reasons)
			continue
		}
		if hasReason(got.Reasons, ReasonOutOfDiff) {
			f.VerifyNotes = appendNote(f.VerifyNotes, ReasonOutOfDiff)
		}
		grounded = append(grounded, f)
	}

	afterCritic, criticRej, usage, criticDegraded := v.critiqueAll(ctx, st, grounded)
	rejections = append(rejections, criticRej...)

	afterLLM, droppedLLM := DedupLLM(afterCritic)
	for _, d := range droppedLLM {
		rejections = append(rejections, Rejection{Finding: d, Stage: "dedup", Reasons: []string{ReasonDedupLLM}})
	}

	proximity := v.review.Verify.Proximity()
	afterAn, _ := DedupAgainstAnalyzers(afterLLM, st.Analyzer, proximity)
	droppedByAn := difference(afterLLM, afterAn)
	for _, d := range droppedByAn {
		reason := ReasonDedupProximity
		if _, r := analyzerCollision(d, st.Analyzer, proximity); r != "" {
			reason = r
		}
		rejections = append(rejections, Rejection{Finding: d, Stage: "dedup", Reasons: []string{reason}})
	}

	survivors := make([]model.Finding, 0, len(afterAn))
	for _, f := range afterAn {
		pack := v.packFor(st, f)
		uncon := unconstrainedOf(st, f)
		fresh := f.ContextFreshness == string(revctx.FreshnessFresh)
		floor := v.gatingFloor(pack)
		reason := ReasonConfidenceBelowFloor
		if uncon {
			u := v.review.Verify.UnconstrainedMin()
			if u > floor {
				floor = u
				reason = ReasonConfidenceBelowFloorUnconstrained
			}
		}
		if f.Confidence < floor {
			rejections = append(rejections, Rejection{Finding: f, Stage: "gating", Reasons: []string{reason}})
			continue
		}
		if !fresh {
			f.VerifyNotes = appendNote(f.VerifyNotes, "provenance:not-fresh")
		}
		if uncon {
			f.VerifyNotes = appendNote(f.VerifyNotes, "provenance:unconstrained")
		}
		pk := rules.Pack{SeverityCap: model.SeverityBlocker}
		if pack != nil {
			pk = *pack
		}
		cor := corroborated(f, st.Analyzer, proximity)
		f.Severity = CalibrateSeverity(f, pk, cor, fresh, uncon)
		f.Verified = true
		survivors = append(survivors, f)
	}

	sort.SliceStable(survivors, func(i, j int) bool { return findingLess(survivors[i], survivors[j]) })
	sort.SliceStable(rejections, func(i, j int) bool {
		a, b := rejections[i], rejections[j]
		if findingLess(a.Finding, b.Finding) {
			return true
		}
		if findingLess(b.Finding, a.Finding) {
			return false
		}
		if a.Stage != b.Stage {
			return a.Stage < b.Stage
		}
		return strings.Join(a.Reasons, ",") < strings.Join(b.Reasons, ",")
	})

	notes := []string{fmt.Sprintf("verify: %d of %d candidates kept (%d rejected)",
		len(survivors), len(candidates), len(rejections))}
	if criticDegraded {
		notes = append(notes, "verify: critic degraded")
	}
	run := &VerifyRun{
		Rejections: rejections,
		Degraded:   criticDegraded,
		Notes:      notes,
		Usage:      usage,
	}
	st.LLM = survivors
	st.Final = append([]model.Finding(nil), survivors...)
	st.VerifyRun = run
	st.Notes = append(st.Notes, notes...)
	if st.ReviewRun != nil && criticDegraded {
		st.ReviewRun.Degraded = true
		st.ReviewRun.Notes = append(st.ReviewRun.Notes, notes[1:]...)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	return nil
}

func (v *Verify) debugReject(f model.Finding, reasons []string) {
	if v == nil || v.log == nil {
		return
	}
	if !v.log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	v.log.Debug("verify reject", "rule", f.RuleID, "path", f.Path, "line", f.Line, "reasons", reasons)
}

func (v *Verify) checkArchitectureCaller(f model.Finding, st *State) GroundingResult {
	if f.Category != string(rules.ClassArchitecture) {
		return GroundingResult{Grounded: true}
	}
	if v == nil || v.idx == nil {
		return GroundingResult{Reasons: []string{ReasonIndexUnavailable}}
	}
	if !architectureClaimCheckable(f, st.Change) {
		return GroundingResult{Reasons: []string{ReasonUnfalsifiableClaim}}
	}
	depth := v.review.Architecture.Depth()
	if architectureCallerInIndex(f, v.idx, st.Change, depth) {
		return GroundingResult{Grounded: true}
	}
	return GroundingResult{Reasons: []string{ReasonCallerSiteNotInIndex}}
}

func (v *Verify) packFor(st *State, f model.Finding) *rules.Pack {
	if v.reg == nil {
		return nil
	}
	var lang model.Language
	if st != nil && st.Change != nil {
		if fc, ok := st.Change.FileByNewPath(f.Path); ok {
			lang = fc.Language
		}
	}
	p, ok := v.reg.Lookup(rules.RiskClass(f.Category), lang)
	if !ok {
		return nil
	}
	return p
}

func (v *Verify) gatingFloor(pack *rules.Pack) float64 {
	floor := v.review.Verify.ConfidenceFloor(v.review.MinConfidence)
	if pack == nil {
		return floor
	}
	packFloor := pack.Evidence.MinConfidence
	if ov, ok := v.review.Packs[pack.ID]; ok && ov.MinConfidence != nil {
		packFloor = *ov.MinConfidence
	}
	if packFloor > floor {
		return packFloor
	}
	return floor
}

func defaultEvidence() rules.EvidenceReq {
	return rules.EvidenceReq{
		RequireSpan:          true,
		SpanMustMatchFile:    true,
		PrimaryOnChangedLine: true,
		MinSpans:             1,
	}
}

func unconstrainedOf(st *State, f model.Finding) bool {
	if st == nil || st.ReviewRun == nil {
		return false
	}
	for _, rec := range st.ReviewRun.Records {
		if rec.Pass.Ref.Path == f.Path && string(rec.Pass.Class) == f.Category {
			return rec.Unconstrained
		}
	}
	return false
}

func corroborated(f model.Finding, analyzers []model.Finding, proximity int) bool {
	for _, an := range analyzers {
		if an.Path == f.Path && lineDistance(f, an) <= proximity {
			return true
		}
	}
	return false
}

func difference(all, kept []model.Finding) []model.Finding {
	type key struct {
		fp, path, rule, title string
		line                  int
	}
	in := make(map[key]struct{}, len(kept))
	for _, f := range kept {
		in[key{f.Fingerprint, f.Path, f.RuleID, f.Title, f.Line}] = struct{}{}
	}
	var out []model.Finding
	for _, f := range all {
		k := key{f.Fingerprint, f.Path, f.RuleID, f.Title, f.Line}
		if _, ok := in[k]; !ok {
			out = append(out, f)
		}
	}
	return out
}

func CalibrateSeverity(f model.Finding, pack rules.Pack, corroborated, fresh, unconstrained bool) model.Severity {
	sev := f.Severity
	if pack.SeverityCap.Valid() && sev.Rank() > pack.SeverityCap.Rank() {
		sev = pack.SeverityCap
	}
	if !corroborated || !fresh || unconstrained {
		return sev
	}
	next := raiseOne(sev)
	if pack.SeverityCap.Valid() && next.Rank() > pack.SeverityCap.Rank() {
		return pack.SeverityCap
	}
	return next
}

func raiseOne(s model.Severity) model.Severity {
	switch s {
	case model.SeverityInfo:
		return model.SeverityMinor
	case model.SeverityMinor:
		return model.SeverityMajor
	case model.SeverityMajor:
		return model.SeverityCritical
	case model.SeverityCritical:
		return model.SeverityBlocker
	default:
		return s
	}
}
