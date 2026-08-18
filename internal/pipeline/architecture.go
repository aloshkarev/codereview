package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

const (
	ruleAPIBreak       = "crev.architecture.api-break"
	ruleContractDrift  = "crev.architecture.contract-drift"
	ruleLayerViolation = "crev.architecture.layer-violation"
)

type Architecture struct {
	idx      *revctx.Index
	provider revctx.Provider
	review   *Review
	parser   *lang.Parser
	cfg      config.Config
	log      *slog.Logger
	reg      *rules.Registry
	loadErr  error
}

func NewArchitecture(idx *revctx.Index, provider revctx.Provider, client llm.Completer, p *lang.Parser, cfg config.Config, log *slog.Logger) *Architecture {
	if log == nil {
		log = slog.Default()
	}
	reg, err := rules.Load()
	if err == nil {
		err = reg.Apply(cfg.Review)
	}
	reviewCfg := cfg.Review
	if reviewCfg.Architecture.PassTimeout != nil {
		reviewCfg.Executor.PassTimeout = reviewCfg.Architecture.PassTimeout
	}
	return &Architecture{
		idx:      idx,
		provider: provider,
		parser:   p,
		cfg:      cfg,
		log:      log,
		reg:      reg,
		loadErr:  err,
		review: NewReview(ReviewOptions{
			Client:    client,
			Registry:  reg,
			Provider:  provider,
			Parser:    p,
			Review:    reviewCfg,
			MaxTokens: cfg.Context.MaxTokens,
			Log:       log,
		}),
	}
}

func (a *Architecture) Name() string { return "architecture" }

func (a *Architecture) Run(ctx context.Context, st *State) error {
	if a == nil {
		return fmt.Errorf("pipeline: nil architecture")
	}
	if st == nil || st.Change == nil {
		return fmt.Errorf("pipeline: nil architecture state")
	}
	if a.loadErr != nil {
		return fmt.Errorf("architecture: load rules: %w", a.loadErr)
	}
	if !a.cfg.Review.Architecture.EnabledPass() {
		st.Notes = append(st.Notes, "architecture: skipped: disabled")
		return nil
	}
	if a.idx == nil {
		st.Notes = append(st.Notes, "architecture: skipped: symbol index unavailable")
		return nil
	}

	layers := a.layerFindings(st)
	st.Analyzer = append(st.Analyzer, layers...)

	symbols := a.changedExportedSymbols(st)
	if len(symbols) == 0 {
		st.Notes = append(st.Notes, "architecture: no changed exported definitions")
		return nil
	}

	depth := a.cfg.Review.Architecture.Depth()
	freshPaths := make([]string, 0, len(symbols))
	for _, s := range symbols {
		freshPaths = append(freshPaths, s.path)
		for _, r := range a.idx.BlastRadius([]string{s.name}, depth) {
			freshPaths = append(freshPaths, r.Path)
		}
	}
	fresh := a.idx.Freshness(freshPaths)
	if fresh != revctx.FreshnessFresh {
		label := string(fresh)
		if label == "" {
			label = string(revctx.FreshnessUnknown)
		}
		st.Notes = append(st.Notes, "architecture: skipped: index freshness is "+label)
		return nil
	}

	jobs, notes := a.collectJobs(ctx, st, symbols)
	st.Notes = append(st.Notes, notes...)
	if len(jobs) == 0 {
		return nil
	}
	results := a.review.runJobs(ctx, jobs)
	records, findings := gatherResults(results)
	kept, dropNotes := a.filterFindings(st, findings)
	st.Notes = append(st.Notes, dropNotes...)
	st.LLM = append(st.LLM, kept...)
	sort.SliceStable(st.LLM, func(i, j int) bool {
		return findingLessArch(st.LLM[i], st.LLM[j])
	})
	if st.ReviewRun == nil {
		st.ReviewRun = &ReviewRun{}
	}
	st.ReviewRun.Records = append(st.ReviewRun.Records, records...)
	for _, rec := range records {
		if rec.Outcome != OutcomeOK && rec.Outcome != OutcomeDropped && rec.Reason != "" {
			st.ReviewRun.Degraded = true
			st.Notes = append(st.Notes, fmt.Sprintf("architecture pass %s %s: %s", rec.Pass.Ref.Path, rec.Outcome, rec.Reason))
		}
		st.ReviewRun.Usage.PromptTokens += rec.Usage.PromptTokens
		st.ReviewRun.Usage.CompletionTokens += rec.Usage.CompletionTokens
		st.ReviewRun.Usage.TotalTokens += rec.Usage.TotalTokens
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("architecture: %w", err)
	}
	return nil
}

type changedSym struct {
	name   string
	path   string
	lang   model.Language
	def    lang.Symbol
	oldSig string
	newSig string
	file   int
}

func (a *Architecture) changedExportedSymbols(st *State) []changedSym {
	if a.parser == nil || st.Change == nil {
		return nil
	}
	var out []changedSym
	for i, fc := range st.Change.Files {
		path := fc.NewPath
		if path == "" || isTestPath(path) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(st.Change.RepoRoot, filepath.FromSlash(path)))
		if err != nil {
			continue
		}
		defs, err := a.parser.Definitions(fc.Language, path, src)
		if err != nil {
			continue
		}
		added := map[int]struct{}{}
		for _, n := range fc.AddedNewLines() {
			added[n] = struct{}{}
		}
		for _, d := range defs {
			if !isExportedSymbol(fc.Language, d.Name, d.Signature) {
				continue
			}
			if !definitionChanged(d, added) {
				continue
			}
			out = append(out, changedSym{
				name:   d.Name,
				path:   path,
				lang:   fc.Language,
				def:    d,
				oldSig: oldSignature(fc, d),
				newSig: d.Signature,
				file:   i,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].path != out[j].path {
			return out[i].path < out[j].path
		}
		if out[i].def.NameLine != out[j].def.NameLine {
			return out[i].def.NameLine < out[j].def.NameLine
		}
		return out[i].name < out[j].name
	})
	return out
}

func definitionChanged(d lang.Symbol, added map[int]struct{}) bool {
	if _, ok := added[d.NameLine]; ok {
		return true
	}
	start := d.StartLine
	if start < 1 {
		start = d.NameLine
	}
	end := d.EndLine
	if end < start {
		end = start
	}
	for n := start; n <= end; n++ {
		if _, ok := added[n]; ok {
			return true
		}
	}
	return false
}

func oldSignature(fc model.FileChange, d lang.Symbol) string {
	for _, h := range fc.Hunks {
		for _, ln := range h.Lines {
			if ln.Kind == model.LineRemoved && (ln.OldLine == d.NameLine || strings.Contains(ln.Text, d.Name+"(") || strings.Contains(ln.Text, d.Name+" ")) {
				return strings.TrimSpace(ln.Text)
			}
		}
	}
	return ""
}

func (a *Architecture) collectJobs(ctx context.Context, st *State, symbols []changedSym) ([]reviewJob, []string) {
	pack, ok := a.reg.Pack("architecture")
	if !ok || pack == nil {
		return nil, []string{"architecture: skipped: pack not found"}
	}
	maxCallers := a.cfg.Review.Architecture.CallerCap()
	depth := a.cfg.Review.Architecture.Depth()
	budget := a.cfg.Context.MaxTokens
	var jobs []reviewJob
	var notes []string
	apiNote := a.apiContractNote(ctx, st)
	layerText := a.layerFactString()
	for _, sym := range symbols {
		refs := a.idx.BlastRadius([]string{sym.name}, depth)
		refs = dropDefSite(refs, sym)
		omitted := 0
		if maxCallers > 0 && len(refs) > maxCallers {
			omitted = len(refs) - maxCallers
			refs = refs[:maxCallers]
		}
		if len(refs) == 0 {
			continue
		}
		items := make([]revctx.Item, 0, len(refs))
		for _, r := range refs {
			items = append(items, revctx.Item{
				Kind:      revctx.KindImpact,
				Path:      r.Path,
				StartLine: r.Line,
				EndLine:   r.Line,
				Symbol:    sym.name,
				Content:   r.Text,
			})
		}
		packed, _ := revctx.PackItems(items, budget)
		if len(packed) < len(items) {
			omitted += len(items) - len(packed)
		}
		extra := map[string]string{
			"changed_symbol": sym.name,
			"new_signature":  sym.newSig,
		}
		if sym.oldSig != "" {
			extra["old_signature"] = sym.oldSig
		}
		if omitted > 0 {
			extra["omitted_callers"] = strconv.Itoa(omitted) + " caller site(s) omitted to fit the budget"
		}
		if apiNote != "" {
			extra["api_contract"] = apiNote
		}
		if layerText != "" {
			extra["layer_edges"] = layerText
		}
		jobs = append(jobs, reviewJob{
			idx:  len(jobs),
			pass: Pass{Ref: HunkRef{FileIndex: sym.file, Path: sym.path, Language: sym.lang}, Class: rules.ClassArchitecture, PackID: "architecture"},
			hunk: model.Hunk{
				NewStart: sym.def.NameLine,
				NewCount: 1,
				Lines: []model.Line{{
					Kind:    model.LineAdded,
					NewLine: sym.def.NameLine,
					Text:    sym.newSig,
				}},
			},
			pack:  pack,
			fresh: revctx.FreshnessFresh,
			ctx: revctx.Pack{
				Items:     packed,
				Freshness: revctx.FreshnessFresh,
			},
			title: st.Change.Title,
			root:  st.Change.RepoRoot,
			extra: extra,
		})
	}
	if apiNote != "" {
		notes = append(notes, "architecture: api_contract "+apiNote)
	}
	return jobs, notes
}

func dropDefSite(refs []revctx.Reference, sym changedSym) []revctx.Reference {
	out := refs[:0]
	for _, r := range refs {
		if r.Path == sym.path && r.Line == sym.def.NameLine {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (a *Architecture) apiContractNote(ctx context.Context, st *State) string {
	if a.provider == nil {
		return "unavailable"
	}
	pack, err := a.provider.Fetch(ctx, revctx.Request{
		RepoRoot:     st.Change.RepoRoot,
		Kind:         revctx.KindAPIContract,
		BudgetTokens: a.cfg.Context.MaxTokens,
	})
	if err != nil {
		return "unavailable"
	}
	if len(pack.Items) == 0 {
		return "unavailable"
	}
	for _, n := range pack.Notes {
		if strings.Contains(n, "does not serve") || strings.Contains(n, "unavailable") {
			return "unavailable"
		}
	}
	return ""
}

func (a *Architecture) filterFindings(st *State, findings []model.Finding) ([]model.Finding, []string) {
	forbidden := a.forbiddenLayerEdges(st)
	var kept []model.Finding
	var notes []string
	for _, f := range findings {
		switch f.RuleID {
		case ruleAPIBreak, ruleContractDrift:
			if !hasExternalCallerSpan(f, st.Change) {
				notes = append(notes, "architecture: discarded "+f.RuleID+": missing caller span")
				continue
			}
			if !architectureCallerInIndex(f, a.idx, st.Change) {
				notes = append(notes, "architecture: discarded "+f.RuleID+": "+ReasonCallerSiteNotInIndex)
				continue
			}
			kept = append(kept, f)
		case ruleLayerViolation:
			if !matchesForbiddenEdge(f, forbidden) {
				notes = append(notes, "architecture: discarded "+f.RuleID+": "+ReasonLayerEdgeNotFound)
				continue
			}
			notes = append(notes, "architecture: discarded "+f.RuleID+": duplicate of computed layer finding")
		default:
			notes = append(notes, "architecture: discarded "+f.RuleID+": "+ReasonUnfalsifiableClaim)
		}
	}
	return kept, notes
}

func hasExternalCallerSpan(f model.Finding, cs *model.ChangeSet) bool {
	if len(f.Evidence) < 2 {
		return false
	}
	changed := map[string]struct{}{}
	if cs != nil {
		for _, fc := range cs.Files {
			if fc.NewPath != "" {
				changed[fc.NewPath] = struct{}{}
			}
		}
	}
	defPath := f.Path
	for _, sp := range f.Evidence {
		if _, ok := changed[sp.Path]; ok && (defPath == "" || defPath == f.Path) {
			defPath = sp.Path
			break
		}
	}
	for _, sp := range f.Evidence {
		if sp.Path != "" && sp.Path != defPath {
			return true
		}
	}
	return false
}

func architectureCallerInIndex(f model.Finding, idx *revctx.Index, cs *model.ChangeSet) bool {
	if idx == nil {
		return false
	}
	symbols := symbolsFromFinding(f, idx, cs)
	if len(symbols) == 0 {
		return false
	}
	type key struct {
		path string
		line int
	}
	allowed := make(map[key]struct{})
	for _, name := range symbols {
		for _, ref := range idx.ReferencesTo(name) {
			allowed[key{ref.Path, ref.Line}] = struct{}{}
		}
		for _, ref := range idx.BlastRadius([]string{name}, 2) {
			allowed[key{ref.Path, ref.Line}] = struct{}{}
		}
	}
	for _, sp := range f.Evidence {
		for line := sp.StartLine; line <= sp.EndLine; line++ {
			if _, ok := allowed[key{sp.Path, line}]; ok {
				return true
			}
		}
	}
	return false
}

func symbolsFromFinding(f model.Finding, idx *revctx.Index, cs *model.ChangeSet) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if cs != nil {
		for _, sp := range f.Evidence {
			if _, ok := cs.FileByNewPath(sp.Path); ok {
				add(idx.EnclosingName(sp.Path, sp.StartLine))
			}
		}
	}
	if len(out) == 0 {
		add(idx.EnclosingName(f.Path, f.Line))
	}
	return out
}

func (a *Architecture) layerFindings(st *State) []model.Finding {
	edges := a.forbiddenLayerEdges(st)
	if len(edges) == 0 {
		return nil
	}
	out := make([]model.Finding, 0, len(edges))
	for _, e := range edges {
		snippet := strings.TrimSpace(e.text)
		out = append(out, model.Finding{
			RuleID:      ruleLayerViolation,
			Category:    string(rules.ClassArchitecture),
			Title:       "layer violation",
			Description: fmt.Sprintf("layer %s may not import layer %s (%s)", e.from, e.to, e.imp),
			Severity:    model.SeverityMajor,
			Confidence:  1.0,
			Origin:      model.OriginAnalyzer,
			Tool:        "crev",
			Path:        e.file,
			Line:        e.line,
			EndLine:     e.line,
			Evidence: []model.EvidenceSpan{{
				Path:      e.file,
				StartLine: e.line,
				EndLine:   e.line,
				Snippet:   snippet,
			}},
			Fingerprint: model.ComputeFingerprint(ruleLayerViolation, e.file, snippet),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Line < out[j].Line
	})
	return out
}

type layerEdge struct {
	file string
	line int
	text string
	imp  string
	from string
	to   string
}

func (a *Architecture) forbiddenLayerEdges(st *State) []layerEdge {
	layers := a.cfg.Review.Architecture.Layers
	if len(layers) == 0 || st.Change == nil {
		return nil
	}
	var out []layerEdge
	for _, fc := range st.Change.Files {
		path := fc.NewPath
		if path == "" {
			continue
		}
		from, ok := layerForPath(layers, path)
		if !ok {
			continue
		}
		abs := filepath.Join(st.Change.RepoRoot, filepath.FromSlash(path))
		src, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		for _, imp := range parseImportEdges(fc.Language, src) {
			resolved := resolveImportPath(fc.Language, path, imp.ImportPath)
			to, ok := layerForImport(layers, resolved)
			if !ok {
				continue
			}
			if layerAllowed(from, to) {
				continue
			}
			out = append(out, layerEdge{
				file: path,
				line: imp.Line,
				text: imp.Text,
				imp:  imp.ImportPath,
				from: from.Name,
				to:   to.Name,
			})
		}
	}
	return out
}

func (a *Architecture) layerFactString() string {
	layers := a.cfg.Review.Architecture.Layers
	if len(layers) == 0 {
		return ""
	}
	var b strings.Builder
	for i, layer := range layers {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s paths=%s may_depend_on=%s", layer.Name, strings.Join(layer.Paths, ","), strings.Join(layer.MayDependOn, ","))
	}
	return b.String()
}

func layerForPath(layers []config.Layer, path string) (config.Layer, bool) {
	slash := filepath.ToSlash(path)
	var best config.Layer
	bestLen := -1
	for _, layer := range layers {
		for _, p := range layer.Paths {
			pref := strings.Trim(filepath.ToSlash(p), "/")
			if pref == "" {
				continue
			}
			if slash == pref || strings.HasPrefix(slash, pref+"/") {
				if len(pref) > bestLen {
					best = layer
					bestLen = len(pref)
				}
			}
		}
	}
	return best, bestLen >= 0
}

func layerForImport(layers []config.Layer, importPath string) (config.Layer, bool) {
	slash := filepath.ToSlash(importPath)
	var best config.Layer
	bestLen := -1
	for _, layer := range layers {
		for _, p := range layer.Paths {
			pref := strings.Trim(filepath.ToSlash(p), "/")
			if pref == "" {
				continue
			}
			if slash == pref || strings.HasSuffix(slash, "/"+pref) || strings.Contains(slash, "/"+pref+"/") || strings.HasPrefix(slash, pref+"/") {
				if len(pref) > bestLen {
					best = layer
					bestLen = len(pref)
				}
			}
		}
	}
	return best, bestLen >= 0
}

func layerAllowed(from, to config.Layer) bool {
	for _, n := range from.MayDependOn {
		if n == to.Name {
			return true
		}
	}
	return false
}

func resolveImportPath(lang model.Language, filePath, imp string) string {
	if lang == model.LangC || lang == model.LangCPP {
		if !strings.HasPrefix(imp, ".") {
			return filepath.ToSlash(imp)
		}
		dir := filepath.ToSlash(filepath.Dir(filePath))
		return filepath.ToSlash(filepath.Clean(filepath.Join(dir, filepath.FromSlash(imp))))
	}
	return filepath.ToSlash(imp)
}

func matchesForbiddenEdge(f model.Finding, edges []layerEdge) bool {
	for _, e := range edges {
		if f.Path == e.file && (f.Line == e.line || spanHits(f.Evidence, e.file, e.line)) {
			return true
		}
	}
	return false
}

func spanHits(spans []model.EvidenceSpan, path string, line int) bool {
	for _, sp := range spans {
		if sp.Path == path && sp.StartLine <= line && line <= sp.EndLine {
			return true
		}
	}
	return false
}

func findingLessArch(a, b model.Finding) bool {
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	if a.RuleID != b.RuleID {
		return a.RuleID < b.RuleID
	}
	return a.Title < b.Title
}
