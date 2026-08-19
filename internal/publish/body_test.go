package publish

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/store"
)

func TestFindingBodyHeadingSeverityAndCategory(t *testing.T) {
	body := FindingBody(model.Finding{
		Severity:    model.SeverityCritical,
		Category:    "security",
		Title:       "hardcoded credential",
		Description: "A secret is embedded in source.",
		Fingerprint: "abc123",
	})
	if !strings.Contains(body, "critical") {
		t.Errorf("body missing severity:\n%s", body)
	}
	if !strings.Contains(body, "security") {
		t.Errorf("body missing category:\n%s", body)
	}
	if strings.TrimSpace(body) == "" || strings.HasPrefix(strings.TrimSpace(body), "\n") {
		t.Error("heading must not be empty")
	}
}

func TestFindingBodyIncludesDescriptionEvidenceSuggestionConfidenceAndMarker(t *testing.T) {
	fp := "deadbeef"
	body := FindingBody(model.Finding{
		Severity:    model.SeverityMajor,
		Category:    "correctness",
		Title:       "nil deref",
		Description: "ptr is used without a nil check.",
		Confidence:  0.91,
		Fingerprint: fp,
		Evidence: []model.EvidenceSpan{{
			Path:      "pkg/api.go",
			StartLine: 10,
			EndLine:   12,
			Snippet:   "if ptr.X {\n\treturn ptr.Y\n}",
		}},
		Suggestion: "if ptr == nil {\n\treturn errNil\n}",
	})
	if !strings.Contains(body, "ptr is used without a nil check.") {
		t.Errorf("missing description:\n%s", body)
	}
	if !strings.Contains(body, "pkg/api.go:10-12") {
		t.Errorf("missing evidence label:\n%s", body)
	}
	if !strings.Contains(body, "if ptr.X {") {
		t.Errorf("missing evidence snippet:\n%s", body)
	}
	if !strings.Contains(body, "```suggestion") {
		t.Errorf("missing suggestion fence:\n%s", body)
	}
	if !strings.Contains(body, "if ptr == nil {") {
		t.Errorf("missing suggestion body:\n%s", body)
	}
	if !strings.Contains(strings.ToLower(body), "confidence") {
		t.Errorf("missing confidence line:\n%s", body)
	}
	marker := store.FingerprintMarker(fp)
	if !strings.HasSuffix(strings.TrimSpace(body), marker) {
		t.Errorf("body must trail with %q, got:\n%s", marker, body)
	}
	if strings.Contains(body, "%!") {
		t.Errorf("unrendered template value:\n%s", body)
	}
}

func TestFindingBodyRendersRedactedSnippetWithoutReconstructingSecret(t *testing.T) {
	secret := "glpat-super-secret-test-token-do-not-leak"
	body := FindingBody(model.Finding{
		Severity:    model.SeverityCritical,
		Category:    "security",
		Title:       "token in source",
		Description: "A GitLab token appears in the diff.",
		Fingerprint: "secfp",
		Evidence: []model.EvidenceSpan{{
			Path:      "cmd/app.go",
			StartLine: 4,
			EndLine:   4,
			Snippet:   `token := "***"`,
		}},
	})
	if strings.Contains(body, secret) {
		t.Fatal("redacted snippet reconstructed the secret")
	}
	if !strings.Contains(body, "***") {
		t.Errorf("expected redacted placeholder in body:\n%s", body)
	}
}

func TestSummaryBodyStartsWithMarkerAndSurfacesHonesty(t *testing.T) {
	body := SummaryBody(&report.Report{
		Findings: []model.Finding{
			{
				Title:          "added-line issue",
				Severity:       model.SeverityMajor,
				Path:           "a.go",
				Line:           3,
				InlineEligible: true,
				Fingerprint:    "a",
			},
			{
				Title:          "out of diff",
				Severity:       model.SeverityMinor,
				Path:           "docs/note.md",
				Line:           1,
				InlineEligible: false,
				Fingerprint:    "b",
			},
		},
		Degraded:           true,
		Incomplete:         true,
		PassesPlanned:      3,
		PassesCompleted:    1,
		PassesFailed:       1,
		PassesDropped:      1,
		TriageDropped:      2,
		UnconstrainedCalls: 4,
		CappedTotal:        5,
		Notes:              []string{"critic timed out"},
		Stats: report.Stats{
			AnalyzersSkipped: []string{"semgrep"},
		},
	}, nil)
	if !strings.HasPrefix(strings.TrimSpace(body), SummaryMarker) {
		t.Errorf("summary must start with %q:\n%s", SummaryMarker, body)
	}
	if !strings.Contains(body, "major") || !strings.Contains(body, "minor") {
		t.Errorf("missing severity counts:\n%s", body)
	}
	if !strings.Contains(strings.ToLower(body), "not posted inline") &&
		!strings.Contains(strings.ToLower(body), "not eligible") {
		t.Errorf("missing not-inline heading:\n%s", body)
	}
	if !strings.Contains(body, "docs/note.md") {
		t.Errorf("missing summary-only finding:\n%s", body)
	}
	if !strings.Contains(body, "semgrep") {
		t.Errorf("missing skipped analyzer:\n%s", body)
	}
	for _, want := range []string{"degraded", "incomplete", "1/3", "triage", "unconstrained", "capped", "critic timed out"} {
		if !strings.Contains(strings.ToLower(body), want) && !strings.Contains(body, want) {
			t.Errorf("honesty field %q missing from:\n%s", want, body)
		}
	}
	if strings.Contains(body, "%!") {
		t.Errorf("unrendered template value:\n%s", body)
	}
}

func TestFindingBodyFencesSnippetContainingTripleBackticks(t *testing.T) {
	fp := "fence-fp"
	snippet := "before\n```\ncode\n```\nafter"
	body := FindingBody(model.Finding{
		Severity:    model.SeverityMinor,
		Category:    "docs",
		Title:       "markdown fence",
		Path:        "x.md",
		Fingerprint: fp,
		Evidence: []model.EvidenceSpan{{
			Path:      "x.md",
			StartLine: 1,
			EndLine:   3,
			Snippet:   snippet,
		}},
	})
	if !strings.Contains(body, "before") || !strings.Contains(body, "code") || !strings.Contains(body, "after") {
		t.Errorf("snippet content missing from body:\n%s", body)
	}
	if !strings.Contains(body, "````") {
		t.Errorf("expected a fence longer than the snippet's triple backticks:\n%s", body)
	}
	marker := store.FingerprintMarker(fp)
	if !strings.HasSuffix(strings.TrimSpace(body), marker) {
		t.Errorf("body must trail with %q, got:\n%s", marker, body)
	}
}
