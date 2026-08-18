package pipeline

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"gitlab.local/tools/codereview/internal/model"
)

func DedupAgainstAnalyzers(llmFindings, analyzerFindings []model.Finding, proximity int) ([]model.Finding, []string) {
	if proximity < 0 {
		proximity = 0
	}
	kept := make([]model.Finding, 0, len(llmFindings))
	var notes []string
	for _, f := range llmFindings {
		drop, reason := analyzerCollision(f, analyzerFindings, proximity)
		if drop {
			notes = append(notes, fmt.Sprintf("%s %s", reason, f.Fingerprint))
			continue
		}
		kept = append(kept, f)
	}
	return kept, notes
}

func analyzerCollision(f model.Finding, analyzers []model.Finding, proximity int) (bool, string) {
	for _, an := range analyzers {
		if an.Origin != model.OriginAnalyzer && an.Origin != "" {
			continue
		}
		if f.Fingerprint != "" && f.Fingerprint == an.Fingerprint {
			return true, ReasonDedupFingerprint
		}
		if f.Path != an.Path {
			continue
		}
		if lineDistance(f, an) > proximity {
			continue
		}
		if addsInformation(f, an) {
			continue
		}
		if sameEssentialClaim(f, an) {
			return true, ReasonDedupProximity
		}
	}
	return false, ""
}

func addsInformation(llmF, an model.Finding) bool {
	if cweAddsInformation(llmF, an) {
		return true
	}
	return hasStructuralExtraSpans(llmF, an)
}

func cweAddsInformation(llmF, an model.Finding) bool {
	llmN, llmOK := cweNumber(llmF.CWE)
	anN, anOK := cweNumber(an.CWE)
	if !llmOK || !anOK || llmN == anN {
		return false
	}
	// A different CWE is added information only when titles are not
	// the same claim with a sticker.
	return jaccard(titleTokens(llmF.Title), titleTokens(an.Title)) < 0.5
}

func hasStructuralExtraSpans(llmF, an model.Finding) bool {
	if !distinctEvidenceSites(llmF.Evidence) {
		return false
	}
	for _, sp := range llmF.Evidence {
		if sp.Path != "" && sp.Path != an.Path {
			return true
		}
	}
	// Same path: a source/sink pair the analyzer did not itself locate.
	return distinctEvidenceSiteCount(an.Evidence) < 2
}

func distinctEvidenceSites(spans []model.EvidenceSpan) bool {
	return distinctEvidenceSiteCount(spans) >= 2
}

func distinctEvidenceSiteCount(spans []model.EvidenceSpan) int {
	seen := make(map[string]struct{}, len(spans))
	for _, sp := range spans {
		k := sp.Path + "\x00" + itoa(sp.StartLine) + "\x00" + itoa(sp.EndLine)
		seen[k] = struct{}{}
	}
	return len(seen)
}

func cweNumber(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	u := strings.ToUpper(s)
	u = strings.TrimPrefix(u, "CWE-")
	if u == "" {
		return "", false
	}
	for _, r := range u {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return u, true
}

func sameEssentialClaim(llmF, an model.Finding) bool {
	if an.RuleID != "" {
		blob := llmF.Title + " " + llmF.Description + " " + llmF.RuleID
		if strings.Contains(blob, an.RuleID) {
			return true
		}
	}
	if llmF.CWE != "" && an.CWE != "" && llmF.CWE == an.CWE {
		return true
	}
	return jaccard(titleTokens(llmF.Title), titleTokens(an.Title)) >= 0.5
}

func titleTokens(s string) map[string]struct{} {
	n := strings.ToLower(model.NormalizeCode(s))
	fields := strings.FieldsFunc(n, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	m := make(map[string]struct{})
	for _, t := range fields {
		if len(t) < 3 {
			continue
		}
		m[t] = struct{}{}
	}
	return m
}

func jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a)
	for k := range b {
		if _, ok := a[k]; !ok {
			union++
		}
	}
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func lineDistance(a, b model.Finding) int {
	a0, a1 := findingSpan(a)
	b0, b1 := findingSpan(b)
	if a1 < b0 {
		return b0 - a1
	}
	if b1 < a0 {
		return a0 - b1
	}
	return 0
}

func findingSpan(f model.Finding) (int, int) {
	lo, hi := f.Line, f.EndLine
	if hi < lo {
		hi = lo
	}
	if lo < 1 {
		lo = hi
	}
	for _, e := range f.Evidence {
		if e.StartLine > 0 && (lo < 1 || e.StartLine < lo) {
			lo = e.StartLine
		}
		if e.EndLine > hi {
			hi = e.EndLine
		}
	}
	return lo, hi
}

func DedupLLM(findings []model.Finding) ([]model.Finding, []model.Finding) {
	if len(findings) == 0 {
		return nil, nil
	}
	order := append([]model.Finding(nil), findings...)
	sort.SliceStable(order, func(i, j int) bool {
		return findingLess(order[i], order[j])
	})
	type group struct {
		best     model.Finding
		dropped  []model.Finding
		seen     map[string]struct{}
		evidence []model.EvidenceSpan
	}
	groups := make([]*group, 0, len(order))
	index := make(map[string]*group)
	for _, f := range order {
		fp := f.Fingerprint
		if fp == "" {
			g := &group{best: f, evidence: append([]model.EvidenceSpan(nil), f.Evidence...)}
			groups = append(groups, g)
			continue
		}
		g, ok := index[fp]
		if !ok {
			g = &group{
				best:     f,
				seen:     make(map[string]struct{}),
				evidence: nil,
			}
			for _, e := range f.Evidence {
				k := evidenceKey(e)
				g.seen[k] = struct{}{}
				g.evidence = append(g.evidence, e)
			}
			index[fp] = g
			groups = append(groups, g)
			continue
		}
		g.evidence = mergeEvidence(g.evidence, g.seen, f.Evidence)
		if f.Confidence > g.best.Confidence {
			old := g.best
			g.best = f
			g.dropped = append(g.dropped, old)
		} else {
			g.dropped = append(g.dropped, f)
		}
	}
	kept := make([]model.Finding, 0, len(groups))
	var dropped []model.Finding
	for _, g := range groups {
		best := g.best
		best.Evidence = g.evidence
		kept = append(kept, best)
		dropped = append(dropped, g.dropped...)
	}
	sort.SliceStable(kept, func(i, j int) bool { return findingLess(kept[i], kept[j]) })
	sort.SliceStable(dropped, func(i, j int) bool { return findingLess(dropped[i], dropped[j]) })
	return kept, dropped
}

func evidenceKey(e model.EvidenceSpan) string {
	return e.Path + "\x00" + itoa(e.StartLine) + "\x00" + itoa(e.EndLine) + "\x00" + e.Snippet
}

func mergeEvidence(dst []model.EvidenceSpan, seen map[string]struct{}, extra []model.EvidenceSpan) []model.EvidenceSpan {
	for _, e := range extra {
		k := evidenceKey(e)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		dst = append(dst, e)
	}
	sort.SliceStable(dst, func(i, j int) bool {
		if dst[i].Path != dst[j].Path {
			return dst[i].Path < dst[j].Path
		}
		if dst[i].StartLine != dst[j].StartLine {
			return dst[i].StartLine < dst[j].StartLine
		}
		if dst[i].EndLine != dst[j].EndLine {
			return dst[i].EndLine < dst[j].EndLine
		}
		return dst[i].Snippet < dst[j].Snippet
	})
	return dst
}

func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}

func findingLess(a, b model.Finding) bool {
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
}
