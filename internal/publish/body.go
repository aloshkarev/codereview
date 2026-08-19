package publish

import (
	"fmt"
	"strings"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/store"
)

// SummaryMarker prefixes every summary note so updates can be identified.
const SummaryMarker = "<!-- crev:summary -->"

// FindingBody renders one inline discussion. The fingerprint marker is the
// trailer: after a crash, ActionReconcile recovers GitLab ids only by
// searching for it. Evidence snippets are copied as the finding carries
// them; a redacted `***` is never widened back to source.
func FindingBody(f model.Finding) string {
	var b strings.Builder
	sev := string(f.Severity)
	cat := f.Category
	if sev == "" {
		sev = "info"
	}
	if cat == "" {
		cat = "general"
	}
	fmt.Fprintf(&b, "### %s (%s)\n\n", sev, cat)
	if f.Title != "" {
		fmt.Fprintf(&b, "**%s**\n\n", f.Title)
	}
	if strings.TrimSpace(f.Description) != "" {
		b.WriteString(strings.TrimSpace(f.Description))
		b.WriteString("\n\n")
	}
	for _, ev := range f.Evidence {
		end := ev.EndLine
		if end < ev.StartLine {
			end = ev.StartLine
		}
		path := ev.Path
		if path == "" {
			path = f.Path
		}
		fmt.Fprintf(&b, "```%s:%d-%d\n", path, ev.StartLine, end)
		b.WriteString(ev.Snippet)
		if !strings.HasSuffix(ev.Snippet, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n\n")
	}
	if strings.TrimSpace(f.Suggestion) != "" {
		b.WriteString("```suggestion\n")
		b.WriteString(f.Suggestion)
		if !strings.HasSuffix(f.Suggestion, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n\n")
	}
	fmt.Fprintf(&b, "Confidence: %.2f\n\n", f.Confidence)
	b.WriteString(store.FingerprintMarker(f.Fingerprint))
	b.WriteByte('\n')
	return b.String()
}

// SummaryBody starts with SummaryMarker and surfaces T16 honesty fields so a
// half-reviewed diff cannot look like a clean success in the note a human reads.
func SummaryBody(rep *report.Report) string {
	var b strings.Builder
	b.WriteString(SummaryMarker)
	b.WriteByte('\n')
	b.WriteString("# crev summary\n\n")
	counts := map[model.Severity]int{}
	var notInline []model.Finding
	if rep != nil {
		for _, f := range rep.Findings {
			counts[f.Severity]++
			if !inlineIntended(f) {
				notInline = append(notInline, f)
			}
		}
	}
	order := []model.Severity{
		model.SeverityBlocker, model.SeverityCritical, model.SeverityMajor,
		model.SeverityMinor, model.SeverityInfo,
	}
	b.WriteString("## Counts by severity\n\n")
	for _, s := range order {
		fmt.Fprintf(&b, "- %s: %d\n", s, counts[s])
	}
	b.WriteByte('\n')
	b.WriteString("## Not posted inline\n\n")
	if len(notInline) == 0 {
		b.WriteString("None.\n\n")
	} else {
		b.WriteString("Findings that were not eligible for inline placement:\n\n")
		for _, f := range notInline {
			fmt.Fprintf(&b, "- `%s:%d` %s\n", f.Path, f.Line, f.Title)
		}
		b.WriteByte('\n')
	}
	b.WriteString("## Skipped analyzers\n\n")
	skipped := []string{}
	if rep != nil {
		skipped = rep.Stats.AnalyzersSkipped
	}
	if len(skipped) == 0 {
		b.WriteString("None.\n\n")
	} else {
		for _, name := range skipped {
			fmt.Fprintf(&b, "- %s\n", name)
		}
		b.WriteByte('\n')
	}
	b.WriteString("## Honesty\n\n")
	if rep == nil {
		b.WriteString("No report.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Degraded: %t\n", rep.Degraded)
	fmt.Fprintf(&b, "Incomplete: %t\n", rep.Incomplete)
	fmt.Fprintf(&b, "Passes: %d/%d completed (%d failed, %d dropped)\n",
		rep.PassesCompleted, rep.PassesPlanned, rep.PassesFailed, rep.PassesDropped)
	fmt.Fprintf(&b, "Triage dropped: %d\n", rep.TriageDropped)
	fmt.Fprintf(&b, "Unconstrained calls: %d\n", rep.UnconstrainedCalls)
	fmt.Fprintf(&b, "Capped: %d\n", rep.CappedTotal)
	if len(rep.Notes) > 0 {
		b.WriteString("Notes:\n")
		for _, n := range rep.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

func inlineIntended(f model.Finding) bool {
	return f.InlineEligible || f.OldLine > 0
}
