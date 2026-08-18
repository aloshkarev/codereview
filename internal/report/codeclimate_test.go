package report

import (
	"encoding/json"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

var codeClimateSeverities = map[string]struct{}{
	"info": {}, "minor": {}, "major": {}, "critical": {}, "blocker": {},
}

func TestCodeClimateRequiredFields(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("no-unused", "src/app.go", "unused variable", model.SeverityMinor, 12),
	}}
	raw, err := CodeClimate(r)
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("len = %d, want 1", len(issues))
	}
	issue := issues[0]
	for _, key := range []string{"description", "check_name", "fingerprint", "severity"} {
		s, _ := issue[key].(string)
		if s == "" {
			t.Errorf("%s is empty", key)
		}
	}
	loc, _ := issue["location"].(map[string]any)
	if loc == nil {
		t.Fatal("location is missing")
	}
	path, _ := loc["path"].(string)
	if path == "" {
		t.Error("location.path is empty")
	}
	lines, _ := loc["lines"].(map[string]any)
	if lines == nil {
		t.Fatal("location.lines is missing")
	}
	begin, ok := lines["begin"].(float64)
	if !ok || begin < 1 {
		t.Errorf("location.lines.begin = %v, want a positive integer", lines["begin"])
	}
}

func TestCodeClimateCheckNameIsRuleIDAndDescriptionIsTitle(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("rule.one", "a.go", "short title", model.SeverityInfo, 3),
	}}
	issue := mustCodeClimateIssue(t, r)
	if issue["check_name"] != "rule.one" {
		t.Errorf("check_name = %v, want rule.one", issue["check_name"])
	}
	if issue["description"] != "short title" {
		t.Errorf("description = %v, want short title (the finding Title)", issue["description"])
	}
	if issue["fingerprint"] != r.Findings[0].Fingerprint {
		t.Errorf("fingerprint = %v, want %s", issue["fingerprint"], r.Findings[0].Fingerprint)
	}
}

func TestCodeClimateSeverityAllowedValues(t *testing.T) {
	sevs := []model.Severity{
		model.SeverityInfo, model.SeverityMinor, model.SeverityMajor,
		model.SeverityCritical, model.SeverityBlocker,
	}
	var findings []model.Finding
	for i, s := range sevs {
		findings = append(findings, testFinding(string(s), "f.go", string(s), s, i+1))
	}
	raw, err := CodeClimate(&Report{Findings: findings})
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(issues) != len(sevs) {
		t.Fatalf("len = %d, want %d", len(issues), len(sevs))
	}
	for i, issue := range issues {
		got, _ := issue["severity"].(string)
		if _, ok := codeClimateSeverities[got]; !ok {
			t.Errorf("issue[%d].severity = %q, want one of info|minor|major|critical|blocker", i, got)
		}
		if got != string(sevs[i]) {
			t.Errorf("issue[%d].severity = %q, want %q", i, got, sevs[i])
		}
	}
}

func TestCodeClimatePathHasNoDotSlashOrAbsolutePrefix(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("r1", "./src/a.go", "t", model.SeverityInfo, 1),
		testFinding("r2", "/abs/b.go", "t", model.SeverityInfo, 2),
		testFinding("r3", "pkg/c.go", "t", model.SeverityInfo, 3),
	}}
	raw, err := CodeClimate(r)
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for i, issue := range issues {
		loc, _ := issue["location"].(map[string]any)
		path, _ := loc["path"].(string)
		if path == "" {
			t.Errorf("issue[%d].location.path is empty", i)
			continue
		}
		if strings.HasPrefix(path, "./") {
			t.Errorf("issue[%d].location.path = %q, must not start with ./", i, path)
		}
		if strings.HasPrefix(path, "/") {
			t.Errorf("issue[%d].location.path = %q, must not start with /", i, path)
		}
	}
}

func TestCodeClimateFirstByteIsArrayNoBOM(t *testing.T) {
	raw, err := CodeClimate(&Report{Findings: []model.Finding{
		testFinding("r", "a.go", "t", model.SeverityInfo, 1),
	}})
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("empty output")
	}
	if raw[0] != '[' {
		t.Errorf("first byte = %q, want '[' (no BOM)", raw[0])
	}
}

func TestCodeClimateEmptyReportIsEmptyArrayNotNull(t *testing.T) {
	raw, err := CodeClimate(&Report{})
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	if string(raw) == "null" {
		t.Fatal("empty report rendered null, want []")
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if issues == nil {
		t.Fatal("unmarshaled nil, want empty slice")
	}
	if len(issues) != 0 {
		t.Errorf("len = %d, want 0", len(issues))
	}
	if len(raw) == 0 || raw[0] != '[' {
		t.Errorf("first byte = %q, want '['", firstByte(raw))
	}
}

func TestCodeClimateIncompleteRunEmitsHonestyIssue(t *testing.T) {
	raw, err := CodeClimate(&Report{Degraded: true, Incomplete: true, PassesPlanned: 2, PassesCompleted: 0})
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(issues) == 0 {
		t.Fatal("incomplete run rendered an empty array; looks like a clean scan")
	}
	issue := issues[0]
	if issue["check_name"] != HonestyIncompleteRuleID {
		t.Errorf("check_name = %v, want %s", issue["check_name"], HonestyIncompleteRuleID)
	}
	for _, key := range []string{"description", "check_name", "fingerprint", "severity"} {
		s, _ := issue[key].(string)
		if s == "" {
			t.Errorf("%s is empty", key)
		}
	}
	loc, _ := issue["location"].(map[string]any)
	if loc == nil {
		t.Fatal("location is missing")
	}
	if _, ok := loc["path"].(string); !ok || loc["path"] == "" {
		t.Error("location.path is empty")
	}
	lines, _ := loc["lines"].(map[string]any)
	begin, _ := lines["begin"].(float64)
	if begin < 1 {
		t.Errorf("location.lines.begin = %v, want a positive integer", lines["begin"])
	}
	if issue["severity"] != "blocker" {
		t.Errorf("severity = %v, want blocker so an all-fail cannot look clean", issue["severity"])
	}
}

func TestCodeClimateZeroLineRendersBeginOne(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("r", "a.go", "t", model.SeverityInfo, 0),
	}}
	issue := mustCodeClimateIssue(t, r)
	loc := issue["location"].(map[string]any)
	begin := loc["lines"].(map[string]any)["begin"].(float64)
	if begin != 1 {
		t.Errorf("location.lines.begin = %v, want 1", begin)
	}
}

func TestCodeClimateEmptyRuleIDReturnsError(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("ok", "a.go", "kept", model.SeverityInfo, 1),
		{
			Path:     "src/app.go",
			Title:    "missing rule",
			Severity: model.SeverityMinor,
			Line:     4,
		},
	}}
	_, err := CodeClimate(r)
	if err == nil {
		t.Fatal("CodeClimate with empty RuleID: want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "1") {
		t.Errorf("error %q must name finding index 1", msg)
	}
	if !strings.Contains(msg, "src/app.go") {
		t.Errorf("error %q must name Path src/app.go", msg)
	}
}

func TestCodeClimateFingerprintFallbackWhenEmpty(t *testing.T) {
	f := testFinding("r", "a.go", "title", model.SeverityInfo, 1)
	f.Fingerprint = ""
	issue := mustCodeClimateIssue(t, &Report{Findings: []model.Finding{f}})
	got, _ := issue["fingerprint"].(string)
	if got == "" {
		t.Fatal("fingerprint is empty; GitLab requires it to track issues across commits")
	}
	want := model.ComputeFingerprint("r", "a.go", "title")
	if got != want {
		t.Errorf("fingerprint = %q, want SHA-256 of RuleID+Path+Title %q", got, want)
	}
}

func mustCodeClimateIssue(t *testing.T, r *Report) map[string]any {
	t.Helper()
	raw, err := CodeClimate(r)
	if err != nil {
		t.Fatalf("CodeClimate: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("len = %d, want 1", len(issues))
	}
	return issues[0]
}

func firstByte(b []byte) byte {
	if len(b) == 0 {
		return 0
	}
	return b[0]
}
