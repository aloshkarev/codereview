package report

import (
	"encoding/json"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

type sarifDoc struct {
	Version string `json:"version"`
	Runs    []struct {
		Tool struct {
			Driver struct {
				Name  string `json:"name"`
				Rules []struct {
					ID string `json:"id"`
				} `json:"rules"`
			} `json:"driver"`
		} `json:"tool"`
		Results []struct {
			RuleID    string `json:"ruleId"`
			RuleIndex int    `json:"ruleIndex"`
			Level     string `json:"level"`
			Message   struct {
				Text string `json:"text"`
			} `json:"message"`
		} `json:"results"`
	} `json:"runs"`
}

func TestSARIFVersionAndDriver(t *testing.T) {
	doc := mustSARIF(t, &Report{Findings: []model.Finding{
		testFinding("r", "a.go", "t", model.SeverityInfo, 1),
	}})
	if doc.Version != "2.1.0" {
		t.Errorf("version = %q, want 2.1.0", doc.Version)
	}
	if len(doc.Runs) != 1 {
		t.Fatalf("len(runs) = %d, want 1", len(doc.Runs))
	}
	if doc.Runs[0].Tool.Driver.Name != "crev" {
		t.Errorf("driver.name = %q, want crev", doc.Runs[0].Tool.Driver.Name)
	}
}

func TestSARIFOneRulePerDistinctRuleID(t *testing.T) {
	doc := mustSARIF(t, &Report{Findings: []model.Finding{
		testFinding("dup", "a.go", "first", model.SeverityMajor, 1),
		testFinding("other", "b.go", "second", model.SeverityMinor, 2),
		testFinding("dup", "c.go", "third", model.SeverityMajor, 3),
	}})
	rules := doc.Runs[0].Tool.Driver.Rules
	if len(rules) != 2 {
		t.Fatalf("len(rules) = %d, want 2 (one per distinct RuleID)", len(rules))
	}
	seen := map[string]int{}
	for _, rule := range rules {
		seen[rule.ID]++
	}
	if seen["dup"] != 1 || seen["other"] != 1 {
		t.Errorf("rules = %v, want one dup and one other", seen)
	}
}

func TestSARIFRuleIndexPointsAtMatchingRule(t *testing.T) {
	doc := mustSARIF(t, &Report{Findings: []model.Finding{
		testFinding("dup", "a.go", "first", model.SeverityMajor, 1),
		testFinding("other", "b.go", "second", model.SeverityMinor, 2),
		testFinding("dup", "c.go", "third", model.SeverityMajor, 3),
	}})
	run := doc.Runs[0]
	if len(run.Results) != 3 {
		t.Fatalf("len(results) = %d, want 3", len(run.Results))
	}
	for i, res := range run.Results {
		if res.RuleIndex < 0 || res.RuleIndex >= len(run.Tool.Driver.Rules) {
			t.Fatalf("results[%d].ruleIndex = %d, out of range", i, res.RuleIndex)
		}
		got := run.Tool.Driver.Rules[res.RuleIndex].ID
		if got != res.RuleID {
			t.Errorf("results[%d].ruleIndex points at %q, want ruleId %q", i, got, res.RuleID)
		}
	}
}

func TestSARIFEmptyRuleIDReturnsError(t *testing.T) {
	_, err := SARIF(&Report{Findings: []model.Finding{
		{
			Path:     "pkg/scan.go",
			Title:    "missing rule",
			Severity: model.SeverityMajor,
			Line:     8,
		},
	}})
	if err == nil {
		t.Fatal("SARIF with empty RuleID: want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "0") {
		t.Errorf("error %q must name finding index 0", msg)
	}
	if !strings.Contains(msg, "pkg/scan.go") {
		t.Errorf("error %q must name Path pkg/scan.go", msg)
	}
}

func TestSARIFLevelMapping(t *testing.T) {
	cases := []struct {
		sev  model.Severity
		want string
	}{
		{model.SeverityBlocker, "error"},
		{model.SeverityCritical, "error"},
		{model.SeverityMajor, "warning"},
		{model.SeverityMinor, "note"},
		{model.SeverityInfo, "note"},
	}
	var findings []model.Finding
	for i, tc := range cases {
		findings = append(findings, testFinding("r."+string(tc.sev), "a.go", string(tc.sev), tc.sev, i+1))
	}
	doc := mustSARIF(t, &Report{Findings: findings})
	if len(doc.Runs[0].Results) != len(cases) {
		t.Fatalf("len(results) = %d, want %d", len(doc.Runs[0].Results), len(cases))
	}
	for i, tc := range cases {
		got := doc.Runs[0].Results[i].Level
		if got != tc.want {
			t.Errorf("severity %s → level %q, want %q", tc.sev, got, tc.want)
		}
	}
}

func TestSARIFFirstByteIsObjectNoBOM(t *testing.T) {
	raw, err := SARIF(&Report{})
	if err != nil {
		t.Fatalf("SARIF: %v", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		t.Errorf("first byte = %q, want '{' (no BOM)", firstByte(raw))
	}
}

func TestSARIFIncompleteRunEmitsHonestyResult(t *testing.T) {
	doc := mustSARIF(t, &Report{Degraded: true, Incomplete: true, PassesPlanned: 2, PassesCompleted: 0})
	if len(doc.Runs) != 1 || len(doc.Runs[0].Results) == 0 {
		t.Fatal("incomplete run rendered no SARIF results; looks like a clean scan")
	}
	found := false
	for _, res := range doc.Runs[0].Results {
		if res.RuleID == HonestyIncompleteRuleID {
			found = true
			if strings.TrimSpace(res.Message.Text) == "" {
				t.Error("honesty result message is empty")
			}
		}
	}
	if !found {
		t.Errorf("want ruleId %s, got %+v", HonestyIncompleteRuleID, doc.Runs[0].Results)
	}
}

func mustSARIF(t *testing.T, r *Report) sarifDoc {
	t.Helper()
	raw, err := SARIF(r)
	if err != nil {
		t.Fatalf("SARIF: %v", err)
	}
	var doc sarifDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, raw)
	}
	return doc
}
