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

// PlacementMiss is a finding that did not land as an inline discussion on
// this run. The summary note lists every one so a human still sees it.
type PlacementMiss struct {
	Finding model.Finding
	Reason  string
}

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
		writeFence(&b, fmt.Sprintf("%s:%d-%d", path, ev.StartLine, end), ev.Snippet)
	}
	if strings.TrimSpace(f.Suggestion) != "" {
		writeFence(&b, "suggestion", f.Suggestion)
	}
	fmt.Fprintf(&b, "Confidence: %.2f\n\n", f.Confidence)
	b.WriteString(store.FingerprintMarker(f.Fingerprint))
	b.WriteByte('\n')
	return b.String()
}

// writeFence emits a CommonMark fenced block whose delimiter is longer than
// any backtick run in content, so a snippet containing ``` cannot close the
// fence early.
func writeFence(b *strings.Builder, info, content string) {
	fence := mdFence(content)
	b.WriteString(fence)
	b.WriteString(info)
	b.WriteByte('\n')
	b.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(fence)
	b.WriteString("\n\n")
}

func mdFence(content string) string {
	longest := 2
	run := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	return strings.Repeat("`", longest+1)
}

// SummaryBody starts with SummaryMarker and surfaces T16 honesty fields so a
// half-reviewed diff cannot look like a clean success in the note a human reads.
// When misses is nil, findings that were never inline-eligible are listed.
// The publisher always passes the run's complete miss list, including
// findings that were eligible but failed to land.
func SummaryBody(rep *report.Report, misses []PlacementMiss) string {
	if misses == nil {
		misses = placementMissesFromReport(rep)
	}
	var b strings.Builder
	b.WriteString(SummaryMarker)
	b.WriteByte('\n')
	b.WriteString("# crev summary\n\n")
	counts := map[model.Severity]int{}
	if rep != nil {
		for _, f := range rep.Findings {
			counts[f.Severity]++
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
	if len(misses) == 0 {
		b.WriteString("None.\n\n")
	} else {
		b.WriteString("Findings that were not posted as inline discussions:\n\n")
		for _, m := range misses {
			f := m.Finding
			line := f.Line
			if line == 0 {
				line = f.OldLine
			}
			reason := strings.TrimSpace(m.Reason)
			if reason == "" {
				reason = "not posted inline"
			}
			fmt.Fprintf(&b, "- `%s:%d` %s — %s\n", f.Path, line, f.Title, reason)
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

func placementMissesFromReport(rep *report.Report) []PlacementMiss {
	if rep == nil {
		return nil
	}
	var out []PlacementMiss
	for _, f := range rep.Findings {
		if inlineIntended(f) {
			continue
		}
		out = append(out, PlacementMiss{Finding: f, Reason: "not eligible for inline placement"})
	}
	return out
}

func inlineIntended(f model.Finding) bool {
	return f.InlineEligible || f.OldLine > 0
}
