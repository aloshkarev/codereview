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
	"unicode/utf8"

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

// Architecture is the merge-request architectural pass. T20 must run
// Review, then Architecture, then Verify (with the same Index on both
// Architecture and Verify). Records and LLM findings append onto State
// so a reversed order cannot wipe the other stage.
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
			if fc.Language == model.LangCPP && inAnonymousNamespace(src, d.StartLine) {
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
				Dropped:   omitted,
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
				notes = append(notes, "architecture: discarded "+f.RuleID+": "+ReasonMissingCallerSite)
				continue
			}
			if !architectureClaimCheckable(f, st.Change) {
				notes = append(notes, "architecture: discarded "+f.RuleID+": "+ReasonUnfalsifiableClaim)
				continue
			}
			if !architectureCallerInIndex(f, a.idx, st.Change, a.cfg.Review.Architecture.Depth()) {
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

func architectureCallerInIndex(f model.Finding, idx *revctx.Index, cs *model.ChangeSet, depth int) bool {
	if idx == nil {
		return false
	}
	if depth < 1 {
		depth = 2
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
		for _, ref := range idx.BlastRadius([]string{name}, depth) {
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
	var best config.Layer
	bestLen := -1
	for _, layer := range layers {
		for _, p := range layer.Paths {
			pref := strings.Trim(filepath.ToSlash(p), "/")
			if pref == "" {
				continue
			}
			if !importMatchesLayer(importPath, pref) {
				continue
			}
			if len(pref) > bestLen {
				best = layer
				bestLen = len(pref)
			}
		}
	}
	return best, bestLen >= 0
}

func importMatchesLayer(importPath, layerPath string) bool {
	slash := strings.Trim(filepath.ToSlash(importPath), "/")
	pref := strings.Trim(filepath.ToSlash(layerPath), "/")
	if pref == "" || slash == "" {
		return false
	}
	if slash == pref || strings.HasPrefix(slash, pref+"/") || strings.HasSuffix(slash, "/"+pref) {
		return true
	}
	// crate::db vs src/db: a trailing segment of the layer path may be a
	// leading segment of the import. A middle-only substring (/api/ inside
	// googleapis) is not a match.
	layerSegs := strings.Split(pref, "/")
	impSegs := strings.Split(slash, "/")
	for i := 0; i < len(layerSegs); i++ {
		suf := strings.Split(strings.Join(layerSegs[i:], "/"), "/")
		if importHasPrefixSegments(impSegs, suf) {
			return true
		}
	}
	return false
}

func importHasPrefixSegments(imp, pref []string) bool {
	if len(pref) == 0 || len(imp) < len(pref) {
		return false
	}
	for i := range pref {
		if imp[i] != pref[i] {
			return false
		}
	}
	return true
}

func layerAllowed(from, to config.Layer) bool {
	if from.Name != "" && from.Name == to.Name {
		return true
	}
	for _, n := range from.MayDependOn {
		if n == to.Name {
			return true
		}
	}
	return false
}

func resolveImportPath(lang model.Language, filePath, imp string) string {
	if lang == model.LangPython {
		return resolvePythonImport(filePath, imp)
	}
	if lang == model.LangC || lang == model.LangCPP {
		if !strings.HasPrefix(imp, ".") {
			return filepath.ToSlash(imp)
		}
		dir := filepath.ToSlash(filepath.Dir(filePath))
		return filepath.ToSlash(filepath.Clean(filepath.Join(dir, filepath.FromSlash(imp))))
	}
	return filepath.ToSlash(imp)
}

func resolvePythonImport(filePath, spec string) string {
	spec = strings.TrimSpace(spec)
	dots := 0
	for dots < len(spec) && spec[dots] == '.' {
		dots++
	}
	rest := strings.ReplaceAll(spec[dots:], ".", "/")
	if dots == 0 {
		return rest
	}
	dir := filepath.ToSlash(filepath.Dir(filePath))
	for i := 0; i < dots-1; i++ {
		dir = filepath.ToSlash(filepath.Dir(dir))
	}
	if rest == "" {
		return strings.Trim(dir, "/")
	}
	return strings.Trim(filepath.ToSlash(filepath.Join(filepath.FromSlash(dir), filepath.FromSlash(rest))), "/")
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

// architectureClaimCheckable is the substance gate. An allowlisted rule id
// plus a real indexed caller is not enough: the claim text must bind both
// evidence spans and name a relation that a checker can confirm. A denylist
// of words such as "coupling" is not this gate — those words can appear in
// a checkable finding, and their absence is not a checkable finding.
func architectureClaimCheckable(f model.Finding, cs *model.ChangeSet) bool {
	defSpan, siteSpan, ok := splitArchitectureSpans(f, cs)
	if !ok {
		return false
	}
	claim := f.Title + " " + f.Description
	if !claimBindsSpan(claim, defSpan.Snippet, siteSpan.Snippet) {
		return false
	}
	if !claimBindsSpan(claim, siteSpan.Snippet, defSpan.Snippet) {
		return false
	}
	switch f.RuleID {
	case ruleAPIBreak:
		return claimHasAPIBreakRelation(claim)
	case ruleContractDrift:
		return claimHasContractRelation(claim)
	default:
		return false
	}
}

func splitArchitectureSpans(f model.Finding, cs *model.ChangeSet) (def, site model.EvidenceSpan, ok bool) {
	changed := map[string]struct{}{}
	if cs != nil {
		for _, fc := range cs.Files {
			if fc.NewPath != "" {
				changed[fc.NewPath] = struct{}{}
			}
		}
	}
	var defs, sites []model.EvidenceSpan
	for _, sp := range f.Evidence {
		if _, in := changed[sp.Path]; in {
			defs = append(defs, sp)
			continue
		}
		if sp.Path != "" {
			sites = append(sites, sp)
		}
	}
	if len(defs) == 0 || len(sites) == 0 {
		return model.EvidenceSpan{}, model.EvidenceSpan{}, false
	}
	return defs[0], sites[0], true
}

func claimBindsSpan(claim, snippet, other string) bool {
	claimN := strings.ToLower(model.NormalizeCode(claim))
	snipN := strings.ToLower(model.NormalizeCode(snippet))
	otherN := strings.ToLower(model.NormalizeCode(other))
	if snipN == "" || claimN == "" {
		return false
	}
	rs := []rune(snipN)
	const minFrag = 6
	for n := len(rs); n >= minFrag; n-- {
		for i := 0; i+n <= len(rs); i++ {
			frag := string(rs[i : i+n])
			if strings.Contains(otherN, frag) {
				continue
			}
			if strings.Contains(claimN, frag) {
				return true
			}
		}
	}
	for _, tok := range identTokens(snipN) {
		if utf8.RuneCountInString(tok) < 4 {
			continue
		}
		if strings.Contains(otherN, tok) {
			continue
		}
		if tokenBoundedContains(claimN, tok) {
			return true
		}
	}
	return false
}

func identTokens(s string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, strings.ToLower(b.String()))
			b.Reset()
		}
	}
	for _, r := range s {
		if isIdentRune(r) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return out
}

func claimHasAPIBreakRelation(claim string) bool {
	c := strings.ToLower(model.NormalizeCode(claim))
	phrases := []string{
		"compile",
		"arity",
		"argument",
		"parameter",
		"too few",
		"too many",
		"type mismatch",
		"return type",
		"extra return",
		"new return",
		"unexported",
		"now private",
		"visibility",
		"wrong number",
	}
	for _, p := range phrases {
		if strings.Contains(c, p) {
			return true
		}
	}
	return false
}

func claimHasContractRelation(claim string) bool {
	c := strings.ToLower(model.NormalizeCode(claim))
	phrases := []string{
		"zero value",
		"zero-value",
		"seriali",
		"wire format",
		"wire-format",
		"version",
		"unmarshal",
		"decode",
		"encode",
		"error contract",
		"error value",
	}
	for _, p := range phrases {
		if strings.Contains(c, p) {
			return true
		}
	}
	return tokenBoundedContains(c, "nil")
}

func inAnonymousNamespace(src []byte, line int) bool {
	lines := splitFileLines(src)
	type frame struct{ anon bool }
	var stack []frame
	for i, ln := range lines {
		if i+1 >= line {
			break
		}
		trim := strings.TrimSpace(ln)
		if c := strings.Index(trim, "//"); c >= 0 {
			trim = strings.TrimSpace(trim[:c])
		}
		opensAnon := anonymousNamespaceOpen(trim)
		for _, r := range ln {
			switch r {
			case '{':
				stack = append(stack, frame{anon: opensAnon})
				opensAnon = false
			case '}':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
	}
	for _, f := range stack {
		if f.anon {
			return true
		}
	}
	return false
}

func anonymousNamespaceOpen(trim string) bool {
	s := strings.TrimSpace(trim)
	if strings.HasPrefix(s, "inline ") {
		s = strings.TrimSpace(s[len("inline "):])
	}
	if !strings.HasPrefix(s, "namespace") {
		return false
	}
	rest := strings.TrimSpace(s[len("namespace"):])
	return strings.HasPrefix(rest, "{")
}
