package report

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestMarkdownMarkerIsFirstLine(t *testing.T) {
	doc := Markdown(&Report{ToolVersion: "crev-test"})
	first, _, _ := strings.Cut(doc, "\n")
	if first != "<!-- crev:summary -->" {
		t.Errorf("first line = %q, want <!-- crev:summary -->", first)
	}
}

func TestMarkdownContainsCountsTableSummaryFooter(t *testing.T) {
	r := &Report{
		Summary:     "Overall the change is small.",
		ToolVersion: "crev 9.9.9 (deadbeef)",
		Findings: []model.Finding{
			testFinding("r1", "b.go", "later", model.SeverityMinor, 2),
			testFinding("r2", "a.go", "first", model.SeverityCritical, 10),
		},
	}
	doc := Markdown(r)
	if !strings.Contains(doc, "critical: 1") {
		t.Error("missing per-severity count for critical: 1")
	}
	if !strings.Contains(doc, "minor: 1") {
		t.Error("missing per-severity count for minor: 1")
	}
	if !strings.Contains(doc, "|") {
		t.Error("missing findings table")
	}
	if !strings.Contains(doc, "Overall the change is small.") {
		t.Error("missing summary text")
	}
	if !strings.Contains(doc, r.ToolVersion) {
		t.Errorf("footer does not name tool version %q", r.ToolVersion)
	}
}

func TestMarkdownTableOrderedBySeverityThenPathThenLine(t *testing.T) {
	r := &Report{
		ToolVersion: "v",
		Findings: []model.Finding{
			testFinding("i", "b.go", "info-b", model.SeverityInfo, 1),
			testFinding("c2", "a.go", "crit-a-20", model.SeverityCritical, 20),
			testFinding("c1", "a.go", "crit-a-5", model.SeverityCritical, 5),
			testFinding("m", "a.go", "major-a", model.SeverityMajor, 1),
			testFinding("c3", "b.go", "crit-b", model.SeverityCritical, 1),
		},
	}
	doc := Markdown(r)
	order := []string{"crit-a-5", "crit-a-20", "crit-b", "major-a", "info-b"}
	pos := 0
	for _, title := range order {
		i := strings.Index(doc[pos:], title)
		if i < 0 {
			t.Fatalf("title %q not found after previous row", title)
		}
		pos += i + len(title)
	}
}

func TestMarkdownEscapesPipesInTableCells(t *testing.T) {
	r := &Report{
		ToolVersion: "v",
		Findings: []model.Finding{
			testFinding("r", "a.go", "uses | pipe", model.SeverityInfo, 1),
		},
	}
	doc := Markdown(r)
	if strings.Contains(doc, "| uses | pipe |") {
		t.Error("unescaped pipe in title broke the table")
	}
	if !strings.Contains(doc, `uses \| pipe`) {
		t.Error("want pipe in title escaped as \\|")
	}
}

func TestMarkdownZeroFindingsHasNoFindingsLineAndMarker(t *testing.T) {
	doc := Markdown(&Report{ToolVersion: "crev-test"})
	first, _, _ := strings.Cut(doc, "\n")
	if first != "<!-- crev:summary -->" {
		t.Errorf("first line = %q, want <!-- crev:summary -->", first)
	}
	if !strings.Contains(strings.ToLower(doc), "no findings") {
		t.Error("zero findings: want an explicit \"no findings\" line")
	}
}
