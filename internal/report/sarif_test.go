package report

import (
	"encoding/json"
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

func TestSARIFFirstByteIsObjectNoBOM(t *testing.T) {
	raw, err := SARIF(&Report{})
	if err != nil {
		t.Fatalf("SARIF: %v", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		t.Errorf("first byte = %q, want '{' (no BOM)", firstByte(raw))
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
