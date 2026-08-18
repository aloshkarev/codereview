package rules

import (
	"fmt"
	"sort"
	"strings"

	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
)

const truncatedMark = "... truncated"

// Input is everything a review-pack prompt may mention. Maps on Extra are
// rendered in sorted key order so identical maps yield identical bytes.
type Input struct {
	Language      model.Language
	Path          string
	Hunk          string
	Enclosing     string
	Context       revctx.Pack
	BudgetTokens  int
	KnownFindings []model.Finding
	MRTitle       string
	Extra         map[string]string
}

// Prompt is a fully rendered LLM request. This package does not send it.
type Prompt struct {
	System string
	User   string
	Role   string
	Schema llm.Schema
}

type promptView struct {
	Path               string
	Language           string
	MRTitle            string
	Hunk               string
	Enclosing          string
	EnclosingTruncated bool
	ContextFreshness   string
	ContextItems       []itemView
	ContextDropped     int
	KnownFindings      []findingView
	Extra              []kv
	PackID             string
	PackTitle          string
	RiskClass          string
	SeverityCap        string
	MinConfidence      float64
}

type itemView struct {
	Kind      string
	Path      string
	StartLine int
	EndLine   int
	Symbol    string
	Content   string
}

type findingView struct {
	RuleID   string
	Path     string
	Line     int
	Severity string
	Title    string
}

type kv struct {
	Key   string
	Value string
}

// Render produces a deterministic prompt. Identical Input values yield
// byte-identical System and User strings. Context is packed with
// context.PackItems; dropped or truncated pieces are named in the user text.
func (p *Pack) Render(in Input) (Prompt, error) {
	if p == nil {
		return Prompt{}, fmt.Errorf("rules: nil pack")
	}
	view, err := buildView(p, in)
	if err != nil {
		return Prompt{}, err
	}
	sys, err := execTemplate(p.sysTmpl, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render system: %w", err)
	}
	user, err := execTemplate(p.userTmpl, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render user: %w", err)
	}
	return Prompt{
		System: sys,
		User:   user,
		Role:   p.Role,
		Schema: llm.Schema{Name: schemaName(p.ID), JSON: p.Schema},
	}, nil
}

func schemaName(id string) string {
	s := strings.ReplaceAll(id, ".", "_")
	if s == "" {
		return "findings"
	}
	return s + "_findings"
}

func buildView(p *Pack, in Input) (promptView, error) {
	enclosing, truncated, items, dropped := packContext(in)
	known := append([]model.Finding(nil), in.KnownFindings...)
	sort.Slice(known, func(i, j int) bool {
		if known[i].Path != known[j].Path {
			return known[i].Path < known[j].Path
		}
		if known[i].Line != known[j].Line {
			return known[i].Line < known[j].Line
		}
		return known[i].RuleID < known[j].RuleID
	})
	findings := make([]findingView, 0, len(known))
	for _, f := range known {
		findings = append(findings, findingView{
			RuleID:   f.RuleID,
			Path:     f.Path,
			Line:     f.Line,
			Severity: f.Severity.String(),
			Title:    f.Title,
		})
	}
	ctxItems := make([]itemView, 0, len(items))
	for _, it := range items {
		ctxItems = append(ctxItems, itemView{
			Kind:      string(it.Kind),
			Path:      it.Path,
			StartLine: it.StartLine,
			EndLine:   it.EndLine,
			Symbol:    it.Symbol,
			Content:   it.Content,
		})
	}
	fresh := string(in.Context.Freshness)
	if fresh == "" {
		fresh = string(revctx.FreshnessUnknown)
	}
	return promptView{
		Path:               in.Path,
		Language:           string(in.Language),
		MRTitle:            in.MRTitle,
		Hunk:               in.Hunk,
		Enclosing:          enclosing,
		EnclosingTruncated: truncated,
		ContextFreshness:   fresh,
		ContextItems:       ctxItems,
		ContextDropped:     dropped + in.Context.Dropped,
		KnownFindings:      findings,
		Extra:              sortedKV(in.Extra),
		PackID:             p.ID,
		PackTitle:          p.Title,
		RiskClass:          string(p.RiskClass),
		SeverityCap:        p.SeverityCap.String(),
		MinConfidence:      p.Evidence.MinConfidence,
	}, nil
}

func packContext(in Input) (enclosing string, truncated bool, items []revctx.Item, dropped int) {
	ctx := append([]revctx.Item(nil), in.Context.Items...)
	if in.BudgetTokens <= 0 {
		return in.Enclosing, false, ctx, 0
	}
	all := make([]revctx.Item, 0, 1+len(ctx))
	hasEnc := in.Enclosing != ""
	if hasEnc {
		all = append(all, revctx.Item{
			Kind:    revctx.KindDefinitions,
			Path:    in.Path,
			Symbol:  "enclosing",
			Content: in.Enclosing,
		})
	}
	all = append(all, ctx...)
	packed, _ := revctx.PackItems(all, in.BudgetTokens)
	if hasEnc && len(packed) > 0 && packed[0].Symbol == "enclosing" {
		enc := packed[0].Content
		trunc := strings.Contains(enc, truncatedMark)
		keptCtx := packed[1:]
		return enc, trunc, keptCtx, len(ctx) - len(keptCtx)
	}
	if hasEnc {
		return "", true, packed, len(ctx) - len(packed)
	}
	return "", false, packed, len(ctx) - len(packed)
}

func sortedKV(m map[string]string) []kv {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]kv, 0, len(keys))
	for _, k := range keys {
		out = append(out, kv{Key: k, Value: m[k]})
	}
	return out
}

// TriageInput is the hunk plus language for the triage template.
// Considered, when non-empty, is the uncertain class set the model may
// decide; the closed enum on the schema is unchanged.
type TriageInput struct {
	Path       string
	Language   model.Language
	Hunk       string
	Considered []string
}

type triageView struct {
	Path     string
	Language string
	Hunk     string
	Classes  []string
}

func triageClassList(considered []string) []string {
	if len(considered) == 0 {
		out := make([]string, 0, 8)
		for _, c := range AllRiskClasses() {
			out = append(out, string(c))
		}
		return out
	}
	seen := map[string]struct{}{string(ClassCorrectness): {}}
	out := []string{string(ClassCorrectness)}
	for _, c := range considered {
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// RenderTriage lists the closed taxonomy and asks the model to select classes.
func (r *Registry) RenderTriage(in TriageInput) (Prompt, error) {
	if r == nil {
		return Prompt{}, fmt.Errorf("rules: nil registry")
	}
	view := triageView{
		Path:     in.Path,
		Language: string(in.Language),
		Hunk:     in.Hunk,
		Classes:  triageClassList(in.Considered),
	}
	sys, err := execTemplate(r.triageSys, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render triage system: %w", err)
	}
	user, err := execTemplate(r.triageUser, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render triage user: %w", err)
	}
	return Prompt{
		System: sys,
		User:   user,
		Role:   "triage",
		Schema: llm.Schema{Name: "triage_classes", JSON: r.triageSchema},
	}, nil
}

// CriticInput is one finding plus the same bounded hunk/context the reviewer saw.
type CriticInput struct {
	Finding      model.Finding
	Language     model.Language
	Path         string
	Hunk         string
	Enclosing    string
	Context      revctx.Pack
	BudgetTokens int
}

type criticView struct {
	Title              string
	Description        string
	Severity           string
	Confidence         float64
	FindingPath        string
	StartLine          int
	EndLine            int
	RuleID             string
	Suggestion         string
	Evidence           []itemView
	Path               string
	Language           string
	Hunk               string
	Enclosing          string
	EnclosingTruncated bool
	ContextFreshness   string
	ContextItems       []itemView
	ContextDropped     int
}

// RenderCritic asks the model to refute one finding on the provided text.
func (r *Registry) RenderCritic(in CriticInput) (Prompt, error) {
	if r == nil {
		return Prompt{}, fmt.Errorf("rules: nil registry")
	}
	packed := Input{
		Language:     in.Language,
		Path:         in.Path,
		Hunk:         in.Hunk,
		Enclosing:    in.Enclosing,
		Context:      in.Context,
		BudgetTokens: in.BudgetTokens,
	}
	enclosing, truncated, items, dropped := packContext(packed)
	ev := make([]itemView, 0, len(in.Finding.Evidence))
	for _, sp := range in.Finding.Evidence {
		ev = append(ev, itemView{
			Path:      sp.Path,
			StartLine: sp.StartLine,
			EndLine:   sp.EndLine,
			Content:   sp.Snippet,
		})
	}
	ctxItems := make([]itemView, 0, len(items))
	for _, it := range items {
		ctxItems = append(ctxItems, itemView{
			Kind:      string(it.Kind),
			Path:      it.Path,
			StartLine: it.StartLine,
			EndLine:   it.EndLine,
			Symbol:    it.Symbol,
			Content:   it.Content,
		})
	}
	fresh := string(in.Context.Freshness)
	if fresh == "" {
		fresh = string(revctx.FreshnessUnknown)
	}
	view := criticView{
		Title:              in.Finding.Title,
		Description:        in.Finding.Description,
		Severity:           in.Finding.Severity.String(),
		Confidence:         in.Finding.Confidence,
		FindingPath:        in.Finding.Path,
		StartLine:          in.Finding.Line,
		EndLine:            in.Finding.EndLine,
		RuleID:             in.Finding.RuleID,
		Suggestion:         in.Finding.Suggestion,
		Evidence:           ev,
		Path:               in.Path,
		Language:           string(in.Language),
		Hunk:               in.Hunk,
		Enclosing:          enclosing,
		EnclosingTruncated: truncated,
		ContextFreshness:   fresh,
		ContextItems:       ctxItems,
		ContextDropped:     dropped + in.Context.Dropped,
	}
	sys, err := execTemplate(r.criticSys, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render critic system: %w", err)
	}
	user, err := execTemplate(r.criticUser, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render critic user: %w", err)
	}
	return Prompt{
		System: sys,
		User:   user,
		Role:   "critic",
		Schema: llm.Schema{Name: "critic_verdict", JSON: r.criticSchema},
	}, nil
}

// SummaryInput is the retained findings plus run statistics for the summary role.
type SummaryInput struct {
	Findings []model.Finding
	Stats    string
}

type summaryView struct {
	Findings []findingView
	Stats    string
}

// RenderSummary asks the model to summarise provided findings only.
func (r *Registry) RenderSummary(in SummaryInput) (Prompt, error) {
	if r == nil {
		return Prompt{}, fmt.Errorf("rules: nil registry")
	}
	known := append([]model.Finding(nil), in.Findings...)
	sort.Slice(known, func(i, j int) bool {
		if known[i].Path != known[j].Path {
			return known[i].Path < known[j].Path
		}
		if known[i].Line != known[j].Line {
			return known[i].Line < known[j].Line
		}
		return known[i].RuleID < known[j].RuleID
	})
	findings := make([]findingView, 0, len(known))
	for _, f := range known {
		findings = append(findings, findingView{
			RuleID:   f.RuleID,
			Path:     f.Path,
			Line:     f.Line,
			Severity: f.Severity.String(),
			Title:    f.Title,
		})
	}
	view := summaryView{Findings: findings, Stats: in.Stats}
	sys, err := execTemplate(r.summarySys, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render summary system: %w", err)
	}
	user, err := execTemplate(r.summaryUser, view)
	if err != nil {
		return Prompt{}, fmt.Errorf("render summary user: %w", err)
	}
	return Prompt{
		System: sys,
		User:   user,
		Role:   "summary",
		Schema: llm.Schema{Name: "review_summary", JSON: r.summarySchema},
	}, nil
}
