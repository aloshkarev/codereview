package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	finding    model.Finding
	verdict    CriticVerdict
	reason     string
	criticText string
	usage      llm.Usage
	drop       bool
	degrade    bool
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
				Finding:      r.finding,
				Stage:        "critic",
				Reasons:      []string{r.reason},
				CriticReason: r.criticText,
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
	verdict, usable := parseCritic(out, provided, job.finding, job.hunk)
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
			finding:    f,
			verdict:    verdict,
			reason:     ReasonCriticRefuted,
			criticText: capCriticReason(out.Reason, job.finding, job.hunk),
			usage:      resp.Usage,
			drop:       true,
		}
	case VerdictUpheld:
		f.VerifyNotes = appendNote(f.VerifyNotes, "critic:upheld")
	case VerdictUncertain:
		f.VerifyNotes = appendNote(f.VerifyNotes, "critic:uncertain")
	}
	return criticResult{finding: f, verdict: verdict, usage: resp.Usage}
}

func parseCritic(out criticAnswer, provided string, f model.Finding, hunk model.Hunk) (CriticVerdict, bool) {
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
		if !refuteCitesCounterSpan(reason, f, hunk) {
			return VerdictUncertain, false
		}
		return v, true
	default:
		return VerdictUncertain, false
	}
}

func refuteCitesCounterSpan(reason string, f model.Finding, hunk model.Hunk) bool {
	prepared := prepareSnippet(reason)
	rN := model.NormalizeCode(prepared)
	rC := compactCode(rN)
	covered := map[int]struct{}{}
	for _, sp := range f.Evidence {
		if sp.Path != "" && sp.Path != f.Path {
			continue
		}
		for ln := sp.StartLine; ln <= sp.EndLine; ln++ {
			covered[ln] = struct{}{}
		}
	}
	for _, ln := range hunk.Lines {
		if ln.NewLine < 1 {
			continue
		}
		if _, same := covered[ln.NewLine]; same {
			continue
		}
		ciN := model.NormalizeCode(prepareSnippet(ln.Text))
		if utf8.RuneCountInString(ciN) < minSnippetRunes {
			continue
		}
		if reasonQuotesCited(rN, rC, ciN) {
			return true
		}
	}
	return false
}

func reasonQuotesCited(reasonN, reasonC, citedN string) bool {
	if utf8.RuneCountInString(citedN) >= minSnippetRunes && tokenBoundedContains(reasonN, citedN) {
		return true
	}
	citedC := compactCode(citedN)
	if utf8.RuneCountInString(citedC) >= minSnippetRunes && tokenBoundedContains(reasonC, citedC) {
		return true
	}
	rs := []rune(citedN)
	for n := len(rs); n >= minSnippetRunes; n-- {
		for i := 0; i+n <= len(rs); i++ {
			frag := string(rs[i : i+n])
			start := runeOffset(citedN, i)
			end := runeOffset(citedN, i+n)
			if !tokenBoundaryAt(citedN, start, end) {
				continue
			}
			if tokenBoundedContains(reasonN, frag) {
				return true
			}
		}
	}
	return false
}

func runeOffset(s string, n int) int {
	if n <= 0 {
		return 0
	}
	i := 0
	for idx := range s {
		if i == n {
			return idx
		}
		i++
	}
	return len(s)
}

func capCriticReason(reason string, f model.Finding, hunk model.Hunk) string {
	scrubbed := scrubCriticReason(reason, f, hunk)
	rs := []rune(scrubbed)
	if len(rs) > criticReasonRuneCap {
		return string(rs[:criticReasonRuneCap])
	}
	return scrubbed
}

func scrubCriticReason(reason string, f model.Finding, hunk model.Hunk) string {
	out := reason
	hadRedaction := false
	replaced := false
	for _, sp := range f.Evidence {
		if !strings.Contains(sp.Snippet, "***") {
			continue
		}
		hadRedaction = true
		cited := citedFromHunk(hunk, sp)
		sn := model.NormalizeCode(prepareSnippet(sp.Snippet))
		ci := model.NormalizeCode(prepareSnippet(cited))
		for _, g := range redactedGaps(sn, ci) {
			if g == "" {
				continue
			}
			if strings.Contains(out, g) {
				out = strings.ReplaceAll(out, g, "***")
				replaced = true
			}
		}
	}
	if hadRedaction && !replaced && looksUnredacted(reason, f) {
		return "sha256:" + shortHash(reason)
	}
	return out
}

func citedFromHunk(hunk model.Hunk, sp model.EvidenceSpan) string {
	var b strings.Builder
	for _, ln := range hunk.Lines {
		if ln.NewLine < sp.StartLine || ln.NewLine > sp.EndLine {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(ln.Text)
	}
	return b.String()
}

func looksUnredacted(reason string, f model.Finding) bool {
	for _, sp := range f.Evidence {
		if !strings.Contains(sp.Snippet, "***") {
			continue
		}
		lhs := strings.SplitN(sp.Snippet, "***", 2)[0]
		if strings.TrimSpace(lhs) != "" && strings.Contains(reason, strings.TrimSpace(lhs)) && !strings.Contains(reason, "***") {
			return true
		}
	}
	return false
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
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
	try := func(path string, line int) (model.Hunk, model.Language, bool) {
		fc, ok := cs.FileByNewPath(path)
		if !ok {
			return model.Hunk{}, "", false
		}
		if h, ok := fc.HunkForNewLine(line); ok && h != nil {
			return *h, fc.Language, true
		}
		if len(fc.Hunks) > 0 {
			return fc.Hunks[0], fc.Language, true
		}
		return model.Hunk{}, fc.Language, true
	}
	// Prefer a changed-file evidence span so an out-of-diff primary still
	// shows the critic the hunk that actually changed.
	for _, sp := range f.Evidence {
		if h, lang, ok := try(sp.Path, sp.StartLine); ok {
			return h, lang
		}
	}
	if h, lang, ok := try(f.Path, f.Line); ok {
		return h, lang
	}
	return model.Hunk{}, ""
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
