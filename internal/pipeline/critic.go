package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"unicode/utf8"

	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

type CriticVerdict string

const (
	VerdictUpheld    CriticVerdict = "upheld"
	VerdictRefuted   CriticVerdict = "refuted"
	VerdictUncertain CriticVerdict = "uncertain"
)

type criticAnswer struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type criticJob struct {
	idx     int
	finding model.Finding
	hunk    model.Hunk
	lang    model.Language
	ctx     revctx.Pack
}

type criticResult struct {
	finding model.Finding
	verdict CriticVerdict
	reason  string
	usage   llm.Usage
	drop    bool
	degrade bool
}

func (v *Verify) critiqueAll(ctx context.Context, st *State, grounded []model.Finding) ([]model.Finding, []Rejection, llm.Usage, bool) {
	if !v.review.CriticEnabled {
		return grounded, nil, llm.Usage{}, false
	}
	jobs := make([]criticJob, len(grounded))
	for i, f := range grounded {
		hunk, lang := hunkForFinding(st.Change, f)
		jobs[i] = criticJob{
			idx:     i,
			finding: f,
			hunk:    hunk,
			lang:    lang,
			ctx:     v.contextFor(st, f),
		}
	}
	results := v.runCriticJobs(ctx, jobs)
	kept := make([]model.Finding, 0, len(results))
	var rejected []Rejection
	var usage llm.Usage
	degraded := false
	for _, r := range results {
		usage.PromptTokens += r.usage.PromptTokens
		usage.CompletionTokens += r.usage.CompletionTokens
		usage.TotalTokens += r.usage.TotalTokens
		if r.usage.Present {
			usage.Present = true
		}
		usage.UnknownCalls += r.usage.UnknownCalls
		for i, n := range r.usage.CompletionsByTier {
			usage.CompletionsByTier[i] += n
		}
		if r.degrade {
			degraded = true
		}
		if r.drop {
			rejected = append(rejected, Rejection{
				Finding: r.finding,
				Stage:   "critic",
				Reasons: []string{r.reason},
			})
			continue
		}
		kept = append(kept, r.finding)
	}
	return kept, rejected, usage, degraded
}

func (v *Verify) runCriticJobs(ctx context.Context, jobs []criticJob) []criticResult {
	results := make([]criticResult, len(jobs))
	if len(jobs) == 0 {
		return results
	}
	workers := v.review.Verify.Concurrency()
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	for i := range jobs {
		job := jobs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					f := job.finding
					f.VerifyNotes = appendNote(f.VerifyNotes, ReasonCriticUnusable)
					results[job.idx] = criticResult{
						finding: f,
						verdict: VerdictUncertain,
						reason:  ReasonCriticUnusable,
						degrade: true,
						drop:    !v.review.Verify.KeepFindingOnUnusable(),
					}
				}
			}()
			select {
			case <-ctx.Done():
				f := job.finding
				f.VerifyNotes = appendNote(f.VerifyNotes, ReasonCriticUnavailable)
				results[job.idx] = criticResult{
					finding: f,
					reason:  ReasonCriticUnavailable,
					degrade: true,
					drop:    !v.review.Verify.KeepFindingOnUnusable(),
				}
				return
			case sem <- struct{}{}:
			}
			defer func() { <-sem }()
			results[job.idx] = v.critiqueOne(ctx, job)
		}()
	}
	wg.Wait()
	return results
}

func (v *Verify) critiqueOne(ctx context.Context, job criticJob) criticResult {
	f := job.finding
	timeout := v.review.Verify.Timeout()
	cctx := ctx
	cancel := func() {}
	if timeout > 0 {
		cctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	if v.client == nil || v.reg == nil {
		f.VerifyNotes = appendNote(f.VerifyNotes, ReasonCriticUnavailable)
		return criticResult{finding: f, reason: ReasonCriticUnavailable, degrade: true, drop: !v.review.Verify.KeepFindingOnUnusable()}
	}

	prompt, err := v.reg.RenderCritic(rules.CriticInput{
		Finding:      job.finding,
		Language:     job.lang,
		Path:         job.finding.Path,
		Hunk:         formatHunk(job.hunk),
		Context:      job.ctx,
		BudgetTokens: v.maxTokens,
	})
	if err != nil {
		f.VerifyNotes = appendNote(f.VerifyNotes, ReasonCriticUnusable)
		return criticResult{finding: f, reason: ReasonCriticUnusable, degrade: true, drop: !v.review.Verify.KeepFindingOnUnusable()}
	}
	if v.log.Enabled(cctx, slog.LevelDebug) {
		v.log.Debug("verify critic", "path", f.Path, "rule", f.RuleID, "prompt", capDebug(prompt.User, debugHunkCap))
	}
	schema := prompt.Schema
	out, resp, err := llm.CompleteJSON[criticAnswer](cctx, v.client, llm.Request{
		Role:   prompt.Role,
		System: prompt.System,
		User:   prompt.User,
		Schema: &schema,
	})
	if err != nil {
		tok := classifyCriticErr(err)
		f.VerifyNotes = appendNote(f.VerifyNotes, tok)
		return criticResult{
			finding: f,
			reason:  tok,
			usage:   resp.Usage,
			degrade: true,
			drop:    !v.review.Verify.KeepFindingOnUnusable(),
		}
	}
	provided := formatHunk(job.hunk)
	for _, sp := range job.finding.Evidence {
		provided += "\n" + sp.Snippet
	}
	verdict, usable := parseCritic(out, provided)
	if !usable {
		f.VerifyNotes = appendNote(f.VerifyNotes, ReasonCriticUnusable)
		return criticResult{
			finding: f,
			verdict: VerdictUncertain,
			reason:  ReasonCriticUnusable,
			usage:   resp.Usage,
			degrade: true,
			drop:    !v.review.Verify.KeepFindingOnUnusable(),
		}
	}
	switch verdict {
	case VerdictRefuted:
		return criticResult{
			finding: f,
			verdict: verdict,
			reason:  ReasonCriticRefuted,
			usage:   resp.Usage,
			drop:    true,
		}
	case VerdictUpheld:
		f.VerifyNotes = appendNote(f.VerifyNotes, "critic:upheld")
	case VerdictUncertain:
		f.VerifyNotes = appendNote(f.VerifyNotes, "critic:uncertain")
	}
	return criticResult{finding: f, verdict: verdict, usage: resp.Usage}
}

func parseCritic(out criticAnswer, provided string) (CriticVerdict, bool) {
	v := CriticVerdict(strings.ToLower(strings.TrimSpace(out.Verdict)))
	reason := strings.TrimSpace(out.Reason)
	if reason == "" {
		return VerdictUncertain, false
	}
	switch v {
	case VerdictUpheld, VerdictUncertain:
		return v, true
	case VerdictRefuted:
		if !evidenceBearing(reason, provided) {
			return VerdictUncertain, false
		}
		return v, true
	default:
		return VerdictUncertain, false
	}
}

func evidenceBearing(reason, provided string) bool {
	r := model.NormalizeCode(reason)
	p := model.NormalizeCode(provided)
	if utf8.RuneCountInString(r) < 6 {
		return false
	}
	rs := []rune(r)
	for i := 0; i+6 <= len(rs); i++ {
		if strings.Contains(p, string(rs[i:i+6])) {
			return true
		}
	}
	rc := compactCode(r)
	pc := compactCode(p)
	if len(rc) >= 6 {
		for i := 0; i+6 <= len(rc); i++ {
			if strings.Contains(pc, rc[i:i+6]) {
				return true
			}
		}
	}
	return false
}

func classifyCriticErr(err error) string {
	if err == nil {
		return ReasonCriticUnavailable
	}
	var se *llm.SchemaError
	if errors.As(err, &se) {
		return ReasonCriticUnusable
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return ReasonCriticUnusable
	}
	msg := err.Error()
	if strings.Contains(msg, "llm: decode") || strings.Contains(msg, "schema") {
		return ReasonCriticUnusable
	}
	return ReasonCriticUnavailable
}

func hunkForFinding(cs *model.ChangeSet, f model.Finding) (model.Hunk, model.Language) {
	if cs == nil {
		return model.Hunk{}, ""
	}
	fc, ok := cs.FileByNewPath(f.Path)
	if !ok {
		return model.Hunk{}, ""
	}
	if h, ok := fc.HunkForNewLine(f.Line); ok && h != nil {
		return *h, fc.Language
	}
	if len(fc.Hunks) > 0 {
		return fc.Hunks[0], fc.Language
	}
	return model.Hunk{}, fc.Language
}

func appendNote(notes []string, note string) []string {
	for _, n := range notes {
		if n == note {
			return notes
		}
	}
	return append(notes, note)
}

func (v *Verify) contextFor(st *State, f model.Finding) revctx.Pack {
	if st != nil && st.Plan != nil {
		for _, hp := range st.Plan.Hunks {
			if hp.Ref.Path == f.Path {
				if v.packs != nil {
					if p, ok := v.packs[hp.Ref]; ok {
						return p
					}
				}
				return revctx.Pack{Freshness: hp.ContextFreshness}
			}
		}
	}
	fresh := revctx.Freshness(f.ContextFreshness)
	if fresh == "" {
		fresh = revctx.FreshnessUnknown
	}
	return revctx.Pack{Freshness: fresh}
}
