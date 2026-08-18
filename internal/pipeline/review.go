package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

const reasonCap = 256

type ReviewOptions struct {
	Client    llm.Completer
	Registry  *rules.Registry
	Provider  revctx.Provider
	Parser    *lang.Parser
	Review    config.Review
	MaxTokens int
	Packs     map[HunkRef]revctx.Pack
	Log       *slog.Logger
}

type Review struct {
	client    llm.Completer
	reg       *rules.Registry
	provider  revctx.Provider
	parser    *lang.Parser
	review    config.Review
	maxTokens int
	packs     map[HunkRef]revctx.Pack
	log       *slog.Logger
}

func NewReview(opts ReviewOptions) *Review {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	return &Review{
		client:    opts.Client,
		reg:       opts.Registry,
		provider:  opts.Provider,
		parser:    opts.Parser,
		review:    opts.Review,
		maxTokens: opts.MaxTokens,
		packs:     opts.Packs,
		log:       log,
	}
}

func (r *Review) Name() string { return "review" }

type packAnswer struct {
	Findings []packFinding `json:"findings"`
}

type packFinding struct {
	RuleID      string               `json:"rule_id"`
	Title       string               `json:"title"`
	Description string               `json:"description"`
	Severity    string               `json:"severity"`
	Confidence  float64              `json:"confidence"`
	Path        string               `json:"path"`
	StartLine   int                  `json:"start_line"`
	EndLine     int                  `json:"end_line"`
	Evidence    []model.EvidenceSpan `json:"evidence"`
	Suggestion  string               `json:"suggestion"`
	CWE         string               `json:"cwe"`
}

type reviewJob struct {
	idx   int
	pass  Pass
	hunk  model.Hunk
	pack  *rules.Pack
	fresh revctx.Freshness
	ctx   revctx.Pack
	known []model.Finding
	title string
	root  string
	extra map[string]string
}

type passResult struct {
	rec      PassRecord
	findings []model.Finding
}

// Run executes every planned pass with bounded concurrency. One pass
// failure or panic does not abort the others. There is no pass-level
// retry: internal/llm already retries transport and schema errors.
// Per-file and per-MR finding caps are applied by T16, not here.
//
// T20 must run Review before Architecture. LLM findings and ReviewRun
// records are appended onto State so Architecture-then-Review cannot
// wipe the architectural pass.
func (r *Review) Run(ctx context.Context, st *State) error {
	if r == nil {
		return fmt.Errorf("pipeline: nil review")
	}
	if st == nil || st.Plan == nil || st.Change == nil {
		return fmt.Errorf("pipeline: nil review state")
	}
	jobs := r.collectJobs(ctx, st)
	results := r.runJobs(ctx, jobs)
	records, findings := gatherResults(results)
	dropped := append([]DroppedPass(nil), st.Plan.Dropped...)
	for _, d := range dropped {
		records = append(records, PassRecord{
			Pass:    d.Pass,
			Outcome: OutcomeDropped,
			Ran:     false,
			Reason:  d.Reason,
		})
	}
	completed, failed := 0, 0
	var usage llm.Usage
	degraded := st.Plan.Degraded
	for _, rec := range records {
		if rec.Outcome == OutcomeDropped {
			continue
		}
		if rec.Outcome == OutcomeOK {
			completed++
		} else {
			failed++
			degraded = true
		}
		usage.PromptTokens += rec.Usage.PromptTokens
		usage.CompletionTokens += rec.Usage.CompletionTokens
		usage.TotalTokens += rec.Usage.TotalTokens
		if rec.Usage.Present {
			usage.Present = true
		}
		usage.UnknownCalls += rec.Usage.UnknownCalls
		for i, n := range rec.Usage.CompletionsByTier {
			usage.CompletionsByTier[i] += n
		}
	}
	note := fmt.Sprintf("review: %d of %d planned passes completed (%d failed, %d dropped)",
		completed, len(jobs), failed, len(dropped))
	notes := []string{note}
	for _, rec := range records {
		if rec.Outcome == OutcomeOK || rec.Outcome == OutcomeDropped {
			continue
		}
		if rec.Reason == "" {
			continue
		}
		// Reason is already capped; it never contains prompt or completion text.
		notes = append(notes, fmt.Sprintf("review pass %s %s %s: %s",
			rec.Pass.Ref.Path, rec.Pass.Class, rec.Outcome, rec.Reason))
	}
	run := &ReviewRun{
		Records:  records,
		Dropped:  dropped,
		Degraded: degraded,
		Notes:    notes,
		Usage:    usage,
	}
	st.LLM = append(st.LLM, findings...)
	if st.ReviewRun == nil {
		st.ReviewRun = run
	} else {
		st.ReviewRun.Records = append(st.ReviewRun.Records, run.Records...)
		st.ReviewRun.Dropped = append(st.ReviewRun.Dropped, run.Dropped...)
		st.ReviewRun.Degraded = st.ReviewRun.Degraded || run.Degraded
		st.ReviewRun.Notes = append(st.ReviewRun.Notes, run.Notes...)
		addUsage(&st.ReviewRun.Usage, run.Usage)
	}
	st.Notes = append(st.Notes, notes...)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("review: %w", err)
	}
	return nil
}

func (r *Review) collectJobs(ctx context.Context, st *State) []reviewJob {
	var jobs []reviewJob
	for _, hp := range st.Plan.Hunks {
		pack := r.hunkContext(ctx, st, hp)
		hunk, ok := hunkByRef(st.Change, hp.Ref)
		if !ok {
			hunk = model.Hunk{}
		}
		known := overlappingFindings(hp.Ref.Path, hunk, st.Analyzer)
		fresh := pack.Freshness
		if fresh == "" {
			fresh = hp.ContextFreshness
		}
		if fresh == "" {
			fresh = revctx.FreshnessUnknown
		}
		for _, p := range hp.Passes {
			var pk *rules.Pack
			if r.reg != nil {
				pk, _ = r.reg.Pack(p.PackID)
			}
			jobs = append(jobs, reviewJob{
				idx:   len(jobs),
				pass:  p,
				hunk:  hunk,
				pack:  pk,
				fresh: fresh,
				ctx:   pack,
				known: known,
				title: st.Change.Title,
				root:  st.Change.RepoRoot,
			})
		}
	}
	return jobs
}

func (r *Review) hunkContext(ctx context.Context, st *State, hp HunkPlan) revctx.Pack {
	if r.packs != nil {
		if p, ok := r.packs[hp.Ref]; ok {
			return p
		}
	}
	if r.provider == nil {
		return revctx.Pack{Freshness: hp.ContextFreshness}
	}
	kinds := []revctx.Kind{revctx.KindDefinitions}
	for _, p := range hp.Passes {
		if p.Class == rules.ClassAPIContract {
			kinds = append(kinds, revctx.KindCallers, revctx.KindAPIContract)
			break
		}
	}
	var out revctx.Pack
	for i, k := range kinds {
		pack, err := r.provider.Fetch(ctx, revctx.Request{
			RepoRoot:     st.Change.RepoRoot,
			Path:         hp.Ref.Path,
			Kind:         k,
			BudgetTokens: r.maxTokens,
		})
		if err != nil {
			out.Notes = append(out.Notes, err.Error())
			out.Freshness = revctx.WorseFreshness(out.Freshness, revctx.FreshnessUnknown)
			continue
		}
		out.Items = append(out.Items, pack.Items...)
		out.Notes = append(out.Notes, pack.Notes...)
		if i == 0 && out.Freshness == "" {
			out.Freshness = pack.Freshness
		} else {
			out.Freshness = revctx.WorseFreshness(out.Freshness, pack.Freshness)
		}
	}
	if out.Freshness == "" {
		out.Freshness = revctx.FreshnessUnknown
	}
	return out
}

func hunkByRef(cs *model.ChangeSet, ref HunkRef) (model.Hunk, bool) {
	if cs == nil || ref.FileIndex < 0 || ref.FileIndex >= len(cs.Files) {
		return model.Hunk{}, false
	}
	f := cs.Files[ref.FileIndex]
	if ref.HunkIndex < 0 || ref.HunkIndex >= len(f.Hunks) {
		return model.Hunk{}, false
	}
	return f.Hunks[ref.HunkIndex], true
}

// runJobs is the reusable worker pool (T17 can feed a different job list).
func (r *Review) runJobs(ctx context.Context, jobs []reviewJob) []passResult {
	results := make([]passResult, len(jobs))
	if len(jobs) == 0 {
		return results
	}
	workers := r.review.Executor.Concurrency()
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
					results[job.idx] = passResult{rec: PassRecord{
						Pass:             job.pass,
						Outcome:          OutcomePanic,
						Ran:              true,
						ContextFreshness: job.fresh,
						Reason:           capReason(fmt.Sprint(p)),
					}}
					r.log.Warn("review pass panicked", "path", job.pass.Ref.Path, "class", string(job.pass.Class))
				}
			}()
			select {
			case <-ctx.Done():
				out := OutcomeError
				if classified, ok := classifyContextErr(ctx.Err()); ok {
					out = classified
				}
				reason := "context done"
				if ctx.Err() != nil {
					reason = ctx.Err().Error()
				}
				results[job.idx] = passResult{rec: PassRecord{
					Pass:             job.pass,
					Outcome:          out,
					Ran:              true,
					ContextFreshness: job.fresh,
					Reason:           capReason(reason),
				}}
				return
			case sem <- struct{}{}:
			}
			defer func() { <-sem }()
			findings, rec := r.runPass(ctx, job)
			results[job.idx] = passResult{rec: rec, findings: findings}
		}()
	}
	wg.Wait()
	return results
}

func (r *Review) runPass(ctx context.Context, job reviewJob) ([]model.Finding, PassRecord) {
	rec := PassRecord{
		Pass:             job.pass,
		Ran:              true,
		ContextFreshness: job.fresh,
	}
	timeout := r.review.Executor.Timeout()
	passCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		passCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	if job.pack == nil {
		rec.Outcome = OutcomeError
		rec.Reason = "pack not found: " + job.pass.PackID
		return nil, rec
	}
	enclosing := r.enclosing(job)
	ctxPack := job.ctx
	if enclosing == "" {
		enclosing, ctxPack = splitEnclosing(job.ctx, job.pass.Ref.Path)
	} else {
		_, ctxPack = splitEnclosing(job.ctx, job.pass.Ref.Path)
	}
	prompt, err := job.pack.Render(rules.Input{
		Language:      job.pass.Ref.Language,
		Path:          job.pass.Ref.Path,
		Hunk:          formatHunk(job.hunk),
		Enclosing:     enclosing,
		Context:       ctxPack,
		BudgetTokens:  r.maxTokens,
		KnownFindings: job.known,
		MRTitle:       job.title,
		Extra:         job.extra,
	})
	if err != nil {
		rec.Outcome = OutcomeError
		rec.Reason = capReason(err.Error())
		return nil, rec
	}
	if r.log.Enabled(passCtx, slog.LevelDebug) {
		r.log.Debug("review pass",
			"path", job.pass.Ref.Path,
			"class", string(job.pass.Class),
			"pack", job.pass.PackID,
			"prompt", capDebug(prompt.User, debugHunkCap),
		)
	}
	schema := prompt.Schema
	out, resp, err := llm.CompleteJSON[packAnswer](passCtx, r.client, llm.Request{
		Role:   prompt.Role,
		System: prompt.System,
		User:   prompt.User,
		Schema: &schema,
	})
	rec.Usage = resp.Usage
	rec.Tier = resp.Tier
	rec.Unconstrained = resp.Tier == llm.TierExtract
	if err != nil {
		rec.Outcome = classifyPassErr(ctx, err)
		rec.Reason = capReason(err.Error())
		return nil, rec
	}
	findings, dropped := mapPackFindings(job, out, resp)
	rec.Findings = len(findings)
	rec.DroppedFindings = dropped
	if dropped > 0 {
		// Illegal severity is a schema-enum miss. Keep mapped findings;
		// do not call the pass ok or it looks like a clean empty review.
		rec.Outcome = OutcomeSchemaInvalid
		rec.Reason = capReason(fmt.Sprintf("severity unparsed, %d finding(s) dropped", dropped))
		return findings, rec
	}
	rec.Outcome = OutcomeOK
	return findings, rec
}

func (r *Review) enclosing(job reviewJob) string {
	if r.parser == nil || job.root == "" {
		return ""
	}
	line := 0
	for _, ln := range job.hunk.Lines {
		if ln.NewLine > 0 {
			line = ln.NewLine
			break
		}
	}
	if line == 0 {
		return ""
	}
	abs := filepath.Join(job.root, filepath.FromSlash(job.pass.Ref.Path))
	src, err := os.ReadFile(abs)
	if err != nil {
		return ""
	}
	sym, ok, err := r.parser.EnclosingDefinition(job.pass.Ref.Language, job.pass.Ref.Path, src, line)
	if err != nil || !ok {
		return ""
	}
	return sliceLines(src, sym.StartLine, sym.EndLine)
}

func sliceLines(src []byte, start, end int) string {
	lines := strings.Split(string(src), "\n")
	if start < 1 {
		start = 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	if start > end {
		return ""
	}
	return strings.Join(lines[start-1:end], "\n")
}

func splitEnclosing(p revctx.Pack, path string) (string, revctx.Pack) {
	rest := p
	rest.Items = nil
	enclosing := ""
	for _, it := range p.Items {
		if enclosing == "" && it.Kind == revctx.KindDefinitions && (it.Path == path || it.Path == "") {
			enclosing = it.Content
			continue
		}
		rest.Items = append(rest.Items, it)
	}
	return enclosing, rest
}

func classifyContextErr(err error) (PassOutcome, bool) {
	if err == nil {
		return "", false
	}
	if errors.Is(err, context.Canceled) {
		return OutcomeCancelled, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return OutcomeTimeout, true
	}
	return "", false
}

func classifyPassErr(parent context.Context, err error) PassOutcome {
	if out, ok := classifyContextErr(parent.Err()); ok {
		return out
	}
	if out, ok := classifyContextErr(err); ok {
		return out
	}
	var se *llm.SchemaError
	if errors.As(err, &se) {
		return OutcomeSchemaInvalid
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return OutcomeSchemaInvalid
	}
	var ute *json.UnmarshalTypeError
	if errors.As(err, &ute) {
		return OutcomeSchemaInvalid
	}
	if strings.Contains(err.Error(), "llm: decode") {
		return OutcomeSchemaInvalid
	}
	return OutcomeError
}

func mapPackFindings(job reviewJob, out packAnswer, resp llm.Response) ([]model.Finding, int) {
	fresh := string(job.fresh)
	if fresh == "" {
		fresh = string(revctx.FreshnessUnknown)
	}
	outF := make([]model.Finding, 0, len(out.Findings))
	dropped := 0
	for _, pf := range out.Findings {
		sev, err := model.ParseSeverity(pf.Severity)
		if err != nil {
			// Unknown tokens are not a rank. Coercing to info fabricates
			// a floor; coercing to the pack cap can inflate garbage.
			dropped++
			continue
		}
		if job.pack != nil && sev.Rank() > job.pack.SeverityCap.Rank() {
			sev = job.pack.SeverityCap
		}
		ruleID := strings.TrimSpace(pf.RuleID)
		if ruleID == "" {
			ruleID = "crev." + string(job.pass.Class) + "." + slug(pf.Title)
		}
		code := codeAtLine(job.hunk, pf.StartLine)
		if code == "" && len(pf.Evidence) > 0 {
			code = pf.Evidence[0].Snippet
		}
		outF = append(outF, model.Finding{
			RuleID:           ruleID,
			Category:         string(job.pass.Class),
			Title:            pf.Title,
			Description:      pf.Description,
			Severity:         sev,
			Confidence:       pf.Confidence,
			Origin:           model.OriginLLM,
			Tool:             resp.Model,
			Path:             pf.Path,
			Line:             pf.StartLine,
			EndLine:          pf.EndLine,
			Evidence:         append([]model.EvidenceSpan(nil), pf.Evidence...),
			Suggestion:       pf.Suggestion,
			CWE:              pf.CWE,
			Fingerprint:      model.ComputeFingerprint(ruleID, pf.Path, code),
			ContextFreshness: fresh,
		})
	}
	return outF, dropped
}

func gatherResults(results []passResult) ([]PassRecord, []model.Finding) {
	records := make([]PassRecord, 0, len(results))
	var findings []model.Finding
	for _, r := range results {
		records = append(records, r.rec)
		findings = append(findings, r.findings...)
	}
	sort.SliceStable(records, func(i, j int) bool {
		return passLess(records[i].Pass, records[j].Pass)
	})
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		return a.Title < b.Title
	})
	return records, findings
}

func passLess(a, b Pass) bool {
	if a.Ref.FileIndex != b.Ref.FileIndex {
		return a.Ref.FileIndex < b.Ref.FileIndex
	}
	if a.Ref.HunkIndex != b.Ref.HunkIndex {
		return a.Ref.HunkIndex < b.Ref.HunkIndex
	}
	if a.Ref.Path != b.Ref.Path {
		return a.Ref.Path < b.Ref.Path
	}
	return classIndex(a.Class) < classIndex(b.Class)
}

func formatHunk(h model.Hunk) string {
	var b strings.Builder
	for i, ln := range h.Lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if ln.NewLine > 0 {
			fmt.Fprintf(&b, "%04d| %s", ln.NewLine, ln.Text)
			continue
		}
		fmt.Fprintf(&b, "    | %s", ln.Text)
	}
	return b.String()
}

func codeAtLine(h model.Hunk, line int) string {
	for _, ln := range h.Lines {
		if ln.NewLine == line {
			return ln.Text
		}
	}
	return ""
}

func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevDash = false
			continue
		}
		if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func capReason(s string) string {
	if len(s) <= reasonCap {
		return s
	}
	return s[:reasonCap] + "..."
}

func addUsage(dst *llm.Usage, src llm.Usage) {
	if dst == nil {
		return
	}
	dst.PromptTokens += src.PromptTokens
	dst.CompletionTokens += src.CompletionTokens
	dst.TotalTokens += src.TotalTokens
	dst.Present = dst.Present || src.Present
	dst.UnknownCalls += src.UnknownCalls
	for i, n := range src.CompletionsByTier {
		dst.CompletionsByTier[i] += n
	}
}
