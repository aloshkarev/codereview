package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

const debugHunkCap = 256

type Options struct {
	Client   llm.Completer
	Registry *rules.Registry
	Review   config.Review
	Index    *revctx.Index
	Context  map[HunkRef]revctx.Pack
	Symbols  map[HunkRef][]lang.Symbol
	Log      *slog.Logger
}

type Triage struct {
	client llm.Completer
	reg    *rules.Registry
	review config.Review
	idx    *revctx.Index
	ctx    map[HunkRef]revctx.Pack
	syms   map[HunkRef][]lang.Symbol
	log    *slog.Logger
}

func NewTriage(opts Options) *Triage {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	return &Triage{
		client: opts.Client,
		reg:    opts.Registry,
		review: opts.Review,
		idx:    opts.Index,
		ctx:    opts.Context,
		syms:   opts.Symbols,
		log:    log,
	}
}

func (t *Triage) Name() string { return "triage" }

type triageJSON struct {
	Classes []string `json:"classes"`
}

type hunkJob struct {
	idx  int
	ref  HunkRef
	hunk model.Hunk
}

func (t *Triage) Run(ctx context.Context, st *State) error {
	if t == nil {
		return fmt.Errorf("pipeline: nil triage")
	}
	if st == nil || st.Change == nil {
		return fmt.Errorf("pipeline: nil triage state")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("triage: %w", err)
	}
	jobs, notes := t.collectJobs(st.Change)
	workers := t.review.Triage.Concurrency()
	if workers < 1 {
		workers = 1
	}
	results := make([]HunkPlan, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	for i := range jobs {
		job := jobs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-ctx.Done():
				results[job.idx] = HunkPlan{Ref: job.ref, Notes: []string{"cancelled"}}
				return
			case sem <- struct{}{}:
			}
			defer func() { <-sem }()
			results[job.idx] = t.planHunk(ctx, job, st.Analyzer)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("triage: %w", err)
	}

	plan := &Plan{Hunks: results, Notes: notes}
	t.applyBudget(plan)
	for _, h := range plan.Hunks {
		if h.Degraded {
			plan.Degraded = true
		}
		plan.Notes = append(plan.Notes, h.Notes...)
	}
	st.Plan = plan
	st.Notes = append(st.Notes, plan.Notes...)
	return nil
}

func (t *Triage) collectJobs(cs *model.ChangeSet) ([]hunkJob, []string) {
	maxFiles := t.review.MaxFilesReviewed
	var jobs []hunkJob
	var notes []string
	reviewed := 0
	for fi := range cs.Files {
		f := cs.Files[fi]
		if f.Binary || f.Generated || f.Vendored {
			notes = append(notes, fmt.Sprintf("skipped %s: binary/generated/vendored", f.NewPath))
			continue
		}
		if f.Language == model.LangOther || f.Language == "" {
			notes = append(notes, fmt.Sprintf("skipped %s: unsupported language", f.NewPath))
			continue
		}
		if maxFiles > 0 && reviewed >= maxFiles {
			notes = append(notes, fmt.Sprintf("skipped %s: max_files_reviewed", f.NewPath))
			continue
		}
		reviewed++
		path := f.NewPath
		if path == "" {
			path = f.OldPath
		}
		for hi := range f.Hunks {
			ref := HunkRef{FileIndex: fi, HunkIndex: hi, Path: path, Language: f.Language}
			jobs = append(jobs, hunkJob{idx: len(jobs), ref: ref, hunk: f.Hunks[hi]})
		}
	}
	return jobs, notes
}

func (t *Triage) planHunk(ctx context.Context, job hunkJob, findings []model.Finding) HunkPlan {
	hunk := job.hunk
	if t.review.MaxHunkLines > 0 && len(hunk.Lines) > t.review.MaxHunkLines {
		hunk.Lines = hunk.Lines[:t.review.MaxHunkLines]
	}
	overlap := overlappingFindings(job.ref.Path, job.hunk, findings)
	in := RuleInput{
		Language: job.ref.Language,
		Path:     job.ref.Path,
		Hunk:     hunk,
		Findings: overlap,
		Symbols:  t.syms[job.ref],
	}
	in = attachTokens(in)
	decisions := Evaluate(in)
	pack, usedCtx := t.packFor(job.ref)
	blast := t.blast(job.ref, pack, in.Symbols)
	decisions, usedCtx = resolveContext(decisions, blast, usedCtx)
	fresh := revctx.FreshnessFresh
	if usedCtx {
		if pack.Freshness != "" {
			fresh = pack.Freshness
		} else {
			fresh = revctx.FreshnessUnknown
		}
	}
	degraded := false
	var notes []string
	if t.needsConsult(decisions) {
		if t.review.Triage.ConsultEnabled() {
			decisions, degraded, notes = t.consult(ctx, job, decisions)
		} else {
			decisions = selectUncertain(decisions)
		}
	}
	decisions = t.filterEnabled(decisions)
	decisions, passes := t.materialize(job.ref, decisions)
	maxSev := 0
	for _, f := range overlap {
		if r := f.Severity.Rank(); r > maxSev {
			maxSev = r
		}
	}
	hp := HunkPlan{
		Ref:              job.ref,
		Decisions:        decisions,
		Passes:           passes,
		Degraded:         degraded,
		ContextFreshness: fresh,
		UsedStaleContext: usedCtx && !freshOK(fresh),
		Notes:            notes,
		linterN:          len(overlap),
		maxSev:           maxSev,
		blastN:           blast,
		changed:          changedLineCount(job.hunk),
	}
	if hp.Passes == nil {
		hp.Passes = []Pass{}
	}
	if t.log.Enabled(ctx, slog.LevelDebug) {
		t.log.Debug("triage hunk",
			"path", job.ref.Path,
			"file_index", job.ref.FileIndex,
			"hunk_index", job.ref.HunkIndex,
			"degraded", degraded,
			"hunk", capDebug(hunkText(job.hunk), debugHunkCap),
		)
	}
	return hp
}

func (t *Triage) packFor(ref HunkRef) (revctx.Pack, bool) {
	if t.ctx == nil {
		return revctx.Pack{}, false
	}
	p, ok := t.ctx[ref]
	return p, ok
}

func (t *Triage) blast(_ HunkRef, pack revctx.Pack, symbols []lang.Symbol) int {
	n := 0
	for _, it := range pack.Items {
		switch it.Kind {
		case revctx.KindCallers, revctx.KindImpact, revctx.KindAPIContract:
			n++
		}
	}
	if t.idx != nil {
		var names []string
		seen := make(map[string]struct{})
		for _, s := range symbols {
			if s.Name == "" {
				continue
			}
			if _, ok := seen[s.Name]; ok {
				continue
			}
			seen[s.Name] = struct{}{}
			names = append(names, s.Name)
		}
		sort.Strings(names)
		n += len(t.idx.BlastRadius(names, 1))
	}
	return n
}

func resolveContext(ds []ClassDecision, blast int, havePack bool) ([]ClassDecision, bool) {
	used := false
	out := append([]ClassDecision(nil), ds...)
	for i, d := range out {
		if d.Class != rules.ClassAPIContract || d.Status != StatusUncertain {
			continue
		}
		used = havePack || blast > 0
		if blast <= 0 {
			out[i] = rejectClass(d.Class, ReasonExportedBodyNoCallers)
		}
	}
	return out, used
}

func freshOK(f revctx.Freshness) bool {
	return f == revctx.FreshnessFresh || f == ""
}

func (t *Triage) needsConsult(ds []ClassDecision) bool {
	for _, d := range ds {
		if d.Status == StatusUncertain {
			return true
		}
	}
	return false
}

func selectUncertain(ds []ClassDecision) []ClassDecision {
	out := append([]ClassDecision(nil), ds...)
	for i, d := range out {
		if d.Status == StatusUncertain {
			out[i].Status = StatusSelect
			out[i].Selected = true
		}
	}
	return out
}

func consideredClasses(ds []ClassDecision) []string {
	out := make([]string, 0, 2)
	for _, d := range ds {
		if d.Status == StatusUncertain {
			out = append(out, string(d.Class))
		}
	}
	return out
}

func (t *Triage) consult(ctx context.Context, job hunkJob, ds []ClassDecision) ([]ClassDecision, bool, []string) {
	if t.client == nil || t.reg == nil {
		return selectUncertain(ds), true, []string{"triage model unavailable"}
	}
	prompt, err := t.reg.RenderTriage(rules.TriageInput{
		Path:       job.ref.Path,
		Language:   job.ref.Language,
		Hunk:       hunkText(job.hunk),
		Considered: consideredClasses(ds),
	})
	if err != nil {
		return selectUncertain(ds), true, []string{"triage prompt: " + err.Error()}
	}
	schema := prompt.Schema
	out, _, err := llm.CompleteJSON[triageJSON](ctx, t.client, llm.Request{
		Role:   prompt.Role,
		System: prompt.System,
		User:   prompt.User,
		Schema: &schema,
	})
	if err != nil {
		t.log.Debug("triage model degraded", "path", job.ref.Path, "err", err.Error())
		return selectUncertain(ds), true, []string{"triage model degraded"}
	}
	chosen := make(map[string]struct{}, len(out.Classes))
	for _, c := range out.Classes {
		chosen[c] = struct{}{}
	}
	merged := append([]ClassDecision(nil), ds...)
	for i, d := range merged {
		if d.Status != StatusUncertain {
			continue
		}
		if _, ok := chosen[string(d.Class)]; ok {
			merged[i] = selectClass(d.Class, ReasonModelSelected)
		} else {
			merged[i] = rejectClass(d.Class, ReasonModelNotSelected)
		}
	}
	return merged, false, nil
}

func (t *Triage) filterEnabled(ds []ClassDecision) []ClassDecision {
	out := append([]ClassDecision(nil), ds...)
	for i, d := range out {
		if !t.review.Triage.ClassEnabled(string(d.Class)) {
			out[i] = rejectClass(d.Class, ReasonClassDisabled)
			continue
		}
		if !inPasses(t.review.Passes, string(d.Class)) {
			out[i] = rejectClass(d.Class, ReasonNotInPasses)
		}
	}
	return out
}

func inPasses(passes []string, class string) bool {
	if len(passes) == 0 {
		return true
	}
	for _, p := range passes {
		if p == class {
			return true
		}
	}
	return false
}

func (t *Triage) materialize(ref HunkRef, ds []ClassDecision) ([]ClassDecision, []Pass) {
	out := append([]ClassDecision(nil), ds...)
	passes := []Pass{}
	if t.reg == nil {
		return out, passes
	}
	for i, d := range out {
		if !d.Selected {
			continue
		}
		pack, ok := t.reg.Lookup(d.Class, ref.Language)
		if !ok {
			out[i] = rejectClass(d.Class, ReasonPackDisabled)
			continue
		}
		passes = append(passes, Pass{Ref: ref, Class: d.Class, PackID: pack.ID})
	}
	return out, passes
}

type ranked struct {
	pass   Pass
	linter int
	sev    int
	weight int
	blast  int
	lines  int
}

func (t *Triage) applyBudget(plan *Plan) {
	capN := t.review.Triage.PassCap()
	var all []ranked
	for i := range plan.Hunks {
		h := &plan.Hunks[i]
		for _, p := range h.Passes {
			all = append(all, ranked{
				pass:   p,
				linter: h.linterN,
				sev:    h.maxSev,
				weight: classWeight(p.Class),
				blast:  h.blastN,
				lines:  h.changed,
			})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.linter != b.linter {
			return a.linter > b.linter
		}
		if a.sev != b.sev {
			return a.sev > b.sev
		}
		if a.weight != b.weight {
			return a.weight > b.weight
		}
		if a.blast != b.blast {
			return a.blast > b.blast
		}
		if a.lines != b.lines {
			return a.lines > b.lines
		}
		if a.pass.Ref.Path != b.pass.Ref.Path {
			return a.pass.Ref.Path < b.pass.Ref.Path
		}
		if a.pass.Ref.FileIndex != b.pass.Ref.FileIndex {
			return a.pass.Ref.FileIndex < b.pass.Ref.FileIndex
		}
		if a.pass.Ref.HunkIndex != b.pass.Ref.HunkIndex {
			return a.pass.Ref.HunkIndex < b.pass.Ref.HunkIndex
		}
		return classIndex(a.pass.Class) < classIndex(b.pass.Class)
	})
	keep := len(all)
	if capN > 0 && capN < keep {
		keep = capN
	}
	type key struct {
		fi, hi int
		class  rules.RiskClass
	}
	kept := make(map[key]Pass, keep)
	for _, r := range all[:keep] {
		kept[key{r.pass.Ref.FileIndex, r.pass.Ref.HunkIndex, r.pass.Class}] = r.pass
	}
	dropped := make([]DroppedPass, 0, len(all)-keep)
	for _, r := range all[keep:] {
		dropped = append(dropped, DroppedPass{
			Pass:   r.pass,
			Reason: ReasonBudgetDropped,
			Rank: RankKey{
				LinterCount:  r.linter,
				MaxSeverity:  r.sev,
				ClassWeight:  r.weight,
				BlastRadius:  r.blast,
				ChangedLines: r.lines,
				Path:         r.pass.Ref.Path,
				FileIndex:    r.pass.Ref.FileIndex,
				HunkIndex:    r.pass.Ref.HunkIndex,
				Class:        string(r.pass.Class),
			},
		})
	}
	plan.Dropped = dropped
	droppedKey := make(map[key]struct{}, len(dropped))
	for _, d := range dropped {
		droppedKey[key{d.Pass.Ref.FileIndex, d.Pass.Ref.HunkIndex, d.Pass.Class}] = struct{}{}
	}
	for i := range plan.Hunks {
		h := &plan.Hunks[i]
		next := make([]Pass, 0, len(h.Passes))
		for _, p := range h.Passes {
			k := key{p.Ref.FileIndex, p.Ref.HunkIndex, p.Class}
			if _, ok := kept[k]; ok {
				next = append(next, p)
				continue
			}
			if _, ok := droppedKey[k]; ok {
				for di, d := range h.Decisions {
					if d.Class == p.Class {
						h.Decisions[di] = rejectClass(p.Class, ReasonBudgetDropped)
					}
				}
			}
		}
		h.Passes = next
	}
}

func classIndex(c rules.RiskClass) int {
	for i, x := range rules.AllRiskClasses() {
		if x == c {
			return i
		}
	}
	return 99
}

func changedLineCount(h model.Hunk) int {
	n := 0
	for _, ln := range h.Lines {
		if ln.Kind == model.LineAdded || ln.Kind == model.LineRemoved {
			n++
		}
	}
	return n
}

func overlappingFindings(path string, h model.Hunk, findings []model.Finding) []model.Finding {
	if len(findings) == 0 {
		return nil
	}
	lines := make(map[int]struct{})
	for _, ln := range h.Lines {
		if ln.NewLine > 0 {
			lines[ln.NewLine] = struct{}{}
		}
	}
	var out []model.Finding
	for _, f := range findings {
		if f.Path != path {
			continue
		}
		if _, ok := lines[f.Line]; ok {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].RuleID < out[j].RuleID
	})
	return out
}

func hunkText(h model.Hunk) string {
	var b strings.Builder
	for i, ln := range h.Lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		switch ln.Kind {
		case model.LineAdded:
			b.WriteByte('+')
		case model.LineRemoved:
			b.WriteByte('-')
		default:
			b.WriteByte(' ')
		}
		b.WriteString(ln.Text)
	}
	return b.String()
}

func capDebug(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func classWeight(c rules.RiskClass) int {
	switch c {
	case rules.ClassSecurity:
		return 80
	case rules.ClassMemory:
		return 70
	case rules.ClassConcurrency:
		return 60
	case rules.ClassErrorHandling:
		return 50
	case rules.ClassResource:
		return 45
	case rules.ClassAPIContract:
		return 40
	case rules.ClassCorrectness:
		return 30
	case rules.ClassPerformance:
		return 20
	default:
		return 0
	}
}
