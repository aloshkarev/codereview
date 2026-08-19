package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/rules"
	"gitlab.local/tools/codereview/internal/version"
)

const debugDropCap = 20

type summaryAnswer struct {
	Text string `json:"text"`
}

type Aggregate struct {
	client  llm.Completer
	idx     *revctx.Index
	review  config.Review
	log     *slog.Logger
	reg     *rules.Registry
	loadErr error
}

func NewAggregate(client llm.Completer, idx *revctx.Index, cfg config.Review, log *slog.Logger) *Aggregate {
	if log == nil {
		log = slog.Default()
	}
	reg, err := rules.Load()
	return &Aggregate{
		client:  client,
		idx:     idx,
		review:  cfg,
		log:     log,
		reg:     reg,
		loadErr: err,
	}
}

func (a *Aggregate) Name() string { return "aggregate" }

func (a *Aggregate) Run(ctx context.Context, st *State) error {
	if a == nil {
		return fmt.Errorf("pipeline: nil aggregate")
	}
	if st == nil || st.Change == nil {
		return fmt.Errorf("pipeline: nil aggregate state")
	}
	if a.loadErr != nil {
		return fmt.Errorf("aggregate: load rules: %w", a.loadErr)
	}
	merged := mergeFindings(st.Analyzer, st.LLM)
	for i := range merged {
		merged[i].InlineEligible = inlineEligible(st.Change, merged[i])
	}
	blast := a.blastMap(merged)
	ranked := Rank(merged, blast)
	kept, capped := capFindings(ranked, a.review.MaxFindingsPerFile, a.review.MaxFindingsTotal)
	a.debugDrops(capped)

	planned, completed, failed, dropped := passCounts(st)
	incomplete := planned > 0 && completed == 0
	reviewDegraded := st.ReviewRun != nil && st.ReviewRun.Degraded
	verifyDegraded := st.VerifyRun != nil && st.VerifyRun.Degraded
	planDegraded := st.Plan != nil && st.Plan.Degraded
	degraded := planDegraded || reviewDegraded || verifyDegraded || incomplete || st.AnalyzerDegraded

	cappedByFile := map[string]int{}
	for _, d := range capped {
		cappedByFile[d.Finding.Path]++
	}

	stats := retainedStats(st, kept)
	var extra []string
	extra = append(extra, capNotes(capped, a.review.MaxFindingsPerFile, a.review.MaxFindingsTotal)...)

	summary, fallback, err := a.summarise(ctx, kept, formatRunStats(st, planned, completed, failed, dropped, degraded, incomplete, kept, capped, cappedByFile))
	if err != nil {
		return err
	}
	if fallback {
		extra = append(extra, "aggregate: used deterministic summary fallback")
	}
	if n := triageDropped(st); n > 0 {
		// Operator-chosen drops (max_passes) stay green; they must
		// still be visible so a zero-pass run is not silent.
		extra = append(extra, fmt.Sprintf("aggregate: %d planned pass(es) dropped by triage", n))
	}
	notes := append(upstreamNotes(st), extra...)
	summary = honestyPrefix(incomplete, degraded, planned, completed, failed, dropped, len(capped)) + summary

	rep := &report.Report{
		Findings:           kept,
		Summary:            summary,
		Refs:               st.Change.Refs,
		Change:             st.Change,
		ProjectPath:        st.Change.ProjectPath,
		MRIID:              st.Change.MRIID,
		Stats:              stats,
		ToolVersion:        version.String(),
		Degraded:           degraded,
		Incomplete:         incomplete,
		SummaryFallback:    fallback,
		PassesPlanned:      planned,
		PassesCompleted:    completed,
		PassesFailed:       failed,
		PassesDropped:      dropped,
		TriageDropped:      triageDropped(st),
		UnconstrainedCalls: unconstrainedCalls(st),
		VerifyDegraded:     verifyDegraded,
		ReviewDegraded:     reviewDegraded,
		CappedTotal:        len(capped),
		CappedByFile:       cappedByFile,
		Capped:             capped,
		Notes:              notes,
		GeneratedAt:        time.Now().UTC(),
	}
	rep.GateFailed = rep.FailsCommitStatus(a.review.FailOn, a.review.Aggregate.FailWhenDegraded())

	st.Final = kept
	st.Summary = summary
	st.Stats = stats
	st.Report = rep
	st.Notes = append(st.Notes, extra...)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("aggregate: %w", err)
	}
	return nil
}

func mergeFindings(analyzer, llmFindings []model.Finding) []model.Finding {
	out := make([]model.Finding, 0, len(analyzer)+len(llmFindings))
	out = append(out, analyzer...)
	out = append(out, llmFindings...)
	return out
}

func inlineEligible(cs *model.ChangeSet, f model.Finding) bool {
	if cs == nil {
		return false
	}
	for _, n := range f.VerifyNotes {
		if n == ReasonOutOfDiff {
			return false
		}
	}
	fc, ok := cs.FileByNewPath(f.Path)
	if !ok {
		return false
	}
	return slices.Contains(fc.AddedNewLines(), f.Line)
}

func (a *Aggregate) blastMap(findings []model.Finding) map[string]int {
	out := make(map[string]int, len(findings))
	for _, f := range findings {
		n := 0
		if a.idx != nil {
			if name := a.idx.EnclosingName(f.Path, f.Line); name != "" {
				n = len(a.idx.BlastRadius([]string{name}, 1))
			}
		}
		if f.Fingerprint != "" {
			out[f.Fingerprint] = n
		}
		if _, ok := out[f.Path]; !ok || n > out[f.Path] {
			out[f.Path] = n
		}
	}
	return out
}

func blastOf(f model.Finding, blast map[string]int) int {
	if blast == nil {
		return 0
	}
	if f.Fingerprint != "" {
		if n, ok := blast[f.Fingerprint]; ok {
			return n
		}
	}
	return blast[f.Path]
}

// Rank orders findings by severity rank, then confidence, then blast
// radius, then a unique ascending tail. Origin and Description follow
// Title so a full eight-key collision cannot leak input order. Same
// inputs always produce the same order. Analyzer and LLM findings
// share this list.
func Rank(findings []model.Finding, blast map[string]int) []model.Finding {
	out := append([]model.Finding(nil), findings...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ra, rb := a.Severity.Rank(), b.Severity.Rank(); ra != rb {
			return ra > rb
		}
		if ca, cb := milliConfidence(a.Confidence), milliConfidence(b.Confidence); ca != cb {
			return ca > cb
		}
		if ba, bb := blastOf(a, blast), blastOf(b, blast); ba != bb {
			return ba > bb
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Fingerprint != b.Fingerprint {
			return a.Fingerprint < b.Fingerprint
		}
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		if a.Origin != b.Origin {
			return a.Origin < b.Origin
		}
		return a.Description < b.Description
	})
	return out
}

func milliConfidence(c float64) int {
	if math.IsNaN(c) || c < 0 {
		c = 0
	}
	if c > 1 {
		c = 1
	}
	return int(math.Round(c * 10000))
}

func capFindings(ranked []model.Finding, perFile, total int) ([]model.Finding, []report.CappedFinding) {
	if perFile < 0 {
		perFile = 0
	}
	if total < 0 {
		total = 0
	}
	fileCount := map[string]int{}
	var afterFile []model.Finding
	var dropped []report.CappedFinding
	for _, f := range ranked {
		if fileCount[f.Path] >= perFile {
			dropped = append(dropped, report.CappedFinding{Finding: f, Reason: "per_file_cap"})
			continue
		}
		fileCount[f.Path]++
		afterFile = append(afterFile, f)
	}
	if total < len(afterFile) {
		for _, f := range afterFile[total:] {
			dropped = append(dropped, report.CappedFinding{Finding: f, Reason: "total_cap"})
		}
		afterFile = afterFile[:total]
	}
	return afterFile, dropped
}

func (a *Aggregate) debugDrops(dropped []report.CappedFinding) {
	if a.log == nil || len(dropped) == 0 {
		return
	}
	n := len(dropped)
	if n > debugDropCap {
		n = debugDropCap
	}
	parts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		f := dropped[i].Finding
		parts = append(parts, fmt.Sprintf("%s:%d", f.Path, f.Line))
	}
	a.log.Debug("aggregate withheld findings", "count", len(dropped), "sample", strings.Join(parts, ","))
}

func passCounts(st *State) (planned, completed, failed, dropped int) {
	if st.ReviewRun == nil {
		return 0, 0, 0, 0
	}
	for _, rec := range st.ReviewRun.Records {
		switch rec.Outcome {
		case OutcomeOK:
			completed++
			planned++
		case OutcomeDropped:
			dropped++
		default:
			failed++
			planned++
		}
	}
	return planned, completed, failed, dropped
}

func triageDropped(st *State) int {
	if st.ReviewRun != nil {
		return len(st.ReviewRun.Dropped)
	}
	if st.Plan != nil {
		return len(st.Plan.Dropped)
	}
	return 0
}

func unconstrainedCalls(st *State) int {
	n := 0
	if st.ReviewRun != nil {
		for _, rec := range st.ReviewRun.Records {
			if rec.Unconstrained {
				n++
			}
		}
		if n == 0 {
			n = st.ReviewRun.Usage.CompletionsByTier[llm.TierExtract]
		}
	}
	if st.VerifyRun != nil {
		n += st.VerifyRun.Usage.CompletionsByTier[llm.TierExtract]
	}
	return n
}

func retainedStats(st *State, kept []model.Finding) report.Stats {
	bySev := map[model.Severity]int{
		model.SeverityInfo:     0,
		model.SeverityMinor:    0,
		model.SeverityMajor:    0,
		model.SeverityCritical: 0,
		model.SeverityBlocker:  0,
	}
	byOrigin := map[model.Origin]int{
		model.OriginAnalyzer: 0,
		model.OriginLLM:      0,
	}
	files := map[string]struct{}{}
	for _, f := range kept {
		bySev[f.Severity]++
		byOrigin[f.Origin]++
		if f.Path != "" {
			files[f.Path] = struct{}{}
		}
	}
	if st.Change != nil {
		for i := range st.Change.Files {
			p := st.Change.Files[i].NewPath
			if p != "" {
				files[p] = struct{}{}
			}
		}
	}
	stats := report.Stats{
		TotalFindings:    len(kept),
		BySeverity:       bySev,
		ByOrigin:         byOrigin,
		FilesReviewed:    len(files),
		AnalyzersRun:     append([]string(nil), st.Stats.AnalyzersRun...),
		AnalyzersSkipped: append([]string(nil), st.Stats.AnalyzersSkipped...),
	}
	if st.ReviewRun != nil {
		stats.PromptTokens += st.ReviewRun.Usage.PromptTokens
		stats.CompletionTokens += st.ReviewRun.Usage.CompletionTokens
		for _, n := range st.ReviewRun.Usage.CompletionsByTier {
			stats.LLMCalls += n
		}
	}
	if st.VerifyRun != nil {
		stats.PromptTokens += st.VerifyRun.Usage.PromptTokens
		stats.CompletionTokens += st.VerifyRun.Usage.CompletionTokens
		for _, n := range st.VerifyRun.Usage.CompletionsByTier {
			stats.LLMCalls += n
		}
	}
	return stats
}

func upstreamNotes(st *State) []string {
	var notes []string
	if st.ReviewRun != nil {
		notes = append(notes, st.ReviewRun.Notes...)
	}
	if st.VerifyRun != nil {
		notes = append(notes, st.VerifyRun.Notes...)
	}
	if st.Plan != nil {
		notes = append(notes, st.Plan.Notes...)
	}
	return notes
}

func capNotes(capped []report.CappedFinding, perFile, total int) []string {
	byFile := map[string]int{}
	totalCap := 0
	for _, d := range capped {
		if d.Reason == "total_cap" {
			totalCap++
			continue
		}
		byFile[d.Finding.Path]++
	}
	var notes []string
	paths := make([]string, 0, len(byFile))
	for p := range byFile {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		notes = append(notes, fmt.Sprintf("aggregate: withheld %d finding(s) in %s (per-file cap %d)", byFile[p], p, perFile))
	}
	if totalCap > 0 {
		notes = append(notes, fmt.Sprintf("aggregate: withheld %d finding(s) (total cap %d)", totalCap, total))
	}
	return notes
}

func formatRunStats(st *State, planned, completed, failed, dropped int, degraded, incomplete bool, kept []model.Finding, capped []report.CappedFinding, byFile map[string]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "passes: %d of %d completed (%d failed, %d dropped)\n", completed, planned, failed, dropped)
	fmt.Fprintf(&b, "triage_dropped: %d\n", triageDropped(st))
	fmt.Fprintf(&b, "degraded: %t\n", degraded)
	fmt.Fprintf(&b, "incomplete: %t\n", incomplete)
	fmt.Fprintf(&b, "verify_degraded: %t\n", st.VerifyRun != nil && st.VerifyRun.Degraded)
	fmt.Fprintf(&b, "unconstrained_calls: %d\n", unconstrainedCalls(st))
	fmt.Fprintf(&b, "findings_retained: %d\n", len(kept))
	fmt.Fprintf(&b, "findings_withheld: %d\n", len(capped))
	if len(byFile) > 0 {
		paths := make([]string, 0, len(byFile))
		for p := range byFile {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		parts := make([]string, 0, len(paths))
		for _, p := range paths {
			parts = append(parts, fmt.Sprintf("%s=%d", p, byFile[p]))
		}
		fmt.Fprintf(&b, "withheld_by_file: %s\n", strings.Join(parts, ","))
	}
	fmt.Fprintf(&b, "by_severity: blocker=%d critical=%d major=%d minor=%d info=%d\n",
		countSev(kept, model.SeverityBlocker), countSev(kept, model.SeverityCritical),
		countSev(kept, model.SeverityMajor), countSev(kept, model.SeverityMinor),
		countSev(kept, model.SeverityInfo))
	fmt.Fprintf(&b, "by_origin: analyzer=%d llm=%d\n",
		countOrigin(kept, model.OriginAnalyzer), countOrigin(kept, model.OriginLLM))
	return b.String()
}

func countSev(findings []model.Finding, s model.Severity) int {
	n := 0
	for _, f := range findings {
		if f.Severity == s {
			n++
		}
	}
	return n
}

func countOrigin(findings []model.Finding, o model.Origin) int {
	n := 0
	for _, f := range findings {
		if f.Origin == o {
			n++
		}
	}
	return n
}

func (a *Aggregate) summarise(ctx context.Context, kept []model.Finding, stats string) (string, bool, error) {
	fallback := deterministicSummary(stats, kept)
	if !a.review.Aggregate.SummaryEnabled() || a.client == nil {
		return fallback, true, nil
	}
	if a.reg == nil {
		return fallback, true, nil
	}
	prompt, err := a.reg.RenderSummary(rules.SummaryInput{Findings: kept, Stats: stats})
	if err != nil {
		return fallback, true, nil
	}
	schema := prompt.Schema
	out, _, err := llm.CompleteJSON[summaryAnswer](ctx, a.client, llm.Request{
		Role:   prompt.Role,
		System: prompt.System,
		User:   prompt.User,
		Schema: &schema,
	})
	if err != nil {
		return fallback, true, nil
	}
	text := strings.TrimSpace(out.Text)
	if text == "" {
		return fallback, true, nil
	}
	return text, false, nil
}

func honestyPrefix(incomplete, degraded bool, planned, completed, failed, dropped, capped int) string {
	if !incomplete && !degraded && capped == 0 {
		return ""
	}
	var b strings.Builder
	if incomplete || degraded {
		b.WriteString("This is not a clean review. ")
		fmt.Fprintf(&b, "%d of %d planned passes completed (%d failed, %d dropped). ", completed, planned, failed, dropped)
	}
	if capped > 0 {
		fmt.Fprintf(&b, "%d verified finding(s) withheld by cap. ", capped)
	}
	return b.String()
}

func deterministicSummary(stats string, kept []model.Finding) string {
	var b strings.Builder
	b.WriteString("[deterministic fallback] ")
	b.WriteString(strings.ReplaceAll(stats, "\n", " "))
	fmt.Fprintf(&b, " Findings published: %d.", len(kept))
	return strings.TrimSpace(b.String())
}
