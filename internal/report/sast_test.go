package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/version"
)

var sastGeneratedAt = time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)

var uuidShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type decodedSAST struct {
	Version         string        `json:"version"`
	Scan            decodedScan   `json:"scan"`
	Vulnerabilities []decodedVuln `json:"vulnerabilities"`
}

type decodedScan struct {
	Analyzer  decodedTool          `json:"analyzer"`
	Scanner   decodedTool          `json:"scanner"`
	Type      string               `json:"type"`
	Status    string               `json:"status"`
	StartTime string               `json:"start_time"`
	EndTime   string               `json:"end_time"`
	Messages  []decodedScanMessage `json:"messages"`
}

type decodedScanMessage struct {
	Level string `json:"level"`
	Value string `json:"value"`
}

type decodedTool struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Version string        `json:"version"`
	Vendor  decodedVendor `json:"vendor"`
}

type decodedVendor struct {
	Name string `json:"name"`
}

type decodedVuln struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Severity    string          `json:"severity"`
	Solution    string          `json:"solution"`
	Identifiers []decodedIdent  `json:"identifiers"`
	Location    decodedLocation `json:"location"`
}

type decodedIdent struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	URL   string `json:"url"`
}

type decodedLocation struct {
	File      string  `json:"file"`
	StartLine float64 `json:"start_line"`
	EndLine   float64 `json:"end_line"`
}

func TestSASTEmptySchemaVersionReturnsError(t *testing.T) {
	_, err := SAST(&Report{GeneratedAt: sastGeneratedAt}, "")
	if err == nil {
		t.Fatal("SAST with empty schema version: want error")
	}
}

func TestSASTSchemaVersionShape(t *testing.T) {
	r := &Report{GeneratedAt: sastGeneratedAt}
	cases := []struct {
		version string
		wantErr bool
	}{
		{"15.2", true},
		{"v15.2.1", true},
		{"15.2.1", false},
	}
	for _, tc := range cases {
		_, err := SAST(r, tc.version)
		if tc.wantErr {
			if err == nil {
				t.Errorf("SAST schema version %q: want error", tc.version)
				continue
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.version) {
				t.Errorf("error %q must name the value %q", msg, tc.version)
			}
			if !strings.Contains(msg, "^[0-9]+\\.[0-9]+\\.[0-9]+$") {
				t.Errorf("error %q must name expected shape ^[0-9]+\\.[0-9]+\\.[0-9]+$", msg)
			}
		} else if err != nil {
			t.Errorf("SAST schema version %q: %v", tc.version, err)
		}
	}
}

func TestSASTZeroGeneratedAtReturnsError(t *testing.T) {
	_, err := SAST(&Report{}, "15.2.1")
	if err == nil {
		t.Fatal("SAST with zero GeneratedAt: want error")
	}
}

func TestSASTEmptyRuleIDReturnsError(t *testing.T) {
	_, err := SAST(&Report{
		GeneratedAt: sastGeneratedAt,
		Findings: []model.Finding{
			{
				Path:     "cmd/crev/main.go",
				Title:    "missing rule",
				Severity: model.SeverityInfo,
				Line:     2,
			},
		},
	}, "15.2.1")
	if err == nil {
		t.Fatal("SAST with empty RuleID: want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "0") {
		t.Errorf("error %q must name finding index 0", msg)
	}
	if !strings.Contains(msg, "cmd/crev/main.go") {
		t.Errorf("error %q must name Path cmd/crev/main.go", msg)
	}
}

func TestSASTDescriptionTruncatedAtSchemaMaximum(t *testing.T) {
	const maxRunes = 1048576
	f := testFinding("r", "a.go", "t", model.SeverityInfo, 1)
	f.Description = strings.Repeat("x", maxRunes+1)
	doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt, Findings: []model.Finding{f}}, "15.2.1")
	got := utf8.RuneCountInString(doc.Vulnerabilities[0].Description)
	if got != maxRunes {
		t.Errorf("description runes = %d, want %d", got, maxRunes)
	}
}

func TestSASTVersionEqualsPassedSchema(t *testing.T) {
	doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt}, "15.2.1")
	if doc.Version != "15.2.1" {
		t.Errorf("version = %q, want 15.2.1", doc.Version)
	}
}

func TestSASTScanMetadata(t *testing.T) {
	generated := time.Date(2026, 8, 18, 6, 0, 0, 0, time.FixedZone("UTC+7", 7*3600))
	r := &Report{
		GeneratedAt: generated,
		Stats:       Stats{Duration: 5 * time.Second},
	}
	doc := mustSAST(t, r, "15.2.1")
	if doc.Scan.Type != "sast" {
		t.Errorf("scan.type = %q, want sast", doc.Scan.Type)
	}
	if doc.Scan.Status != "success" {
		t.Errorf("scan.status = %q, want success", doc.Scan.Status)
	}
	if len(doc.Scan.Messages) != 0 {
		t.Errorf("clean scan.messages = %+v, want omitted", doc.Scan.Messages)
	}
	assertDecodedTool(t, "analyzer", doc.Scan.Analyzer)
	assertDecodedTool(t, "scanner", doc.Scan.Scanner)
	if doc.Scan.StartTime != "2026-08-17T23:00:00" {
		t.Errorf("scan.start_time = %q, want 2026-08-17T23:00:00 (UTC, no offset)", doc.Scan.StartTime)
	}
	if doc.Scan.EndTime != "2026-08-17T23:00:05" {
		t.Errorf("scan.end_time = %q, want 2026-08-17T23:00:05", doc.Scan.EndTime)
	}
}

func TestSASTVulnerabilityRequiredFieldsAndSeverityMapping(t *testing.T) {
	mapping := []struct {
		in   model.Severity
		want string
	}{
		{model.SeverityInfo, "Info"},
		{model.SeverityMinor, "Low"},
		{model.SeverityMajor, "Medium"},
		{model.SeverityCritical, "High"},
		{model.SeverityBlocker, "Critical"},
	}
	allowed := map[string]struct{}{
		"Info": {}, "Unknown": {}, "Low": {}, "Medium": {}, "High": {}, "Critical": {},
	}
	var findings []model.Finding
	for i, tc := range mapping {
		findings = append(findings, testFinding("rule."+string(tc.in), "src/f.go", string(tc.in), tc.in, i+2))
	}
	doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt, Findings: findings}, "15.2.1")
	if len(doc.Vulnerabilities) != len(mapping) {
		t.Fatalf("len(vulnerabilities) = %d, want %d", len(doc.Vulnerabilities), len(mapping))
	}
	for i, tc := range mapping {
		v := doc.Vulnerabilities[i]
		if v.ID == "" {
			t.Errorf("vulnerabilities[%d].id is empty", i)
		}
		if !uuidShape.MatchString(v.ID) {
			t.Errorf("vulnerabilities[%d].id = %q, want UUID shape 8-4-4-4-12", i, v.ID)
		}
		if len(v.Identifiers) < 1 {
			t.Errorf("vulnerabilities[%d].identifiers is empty", i)
		} else {
			id0 := v.Identifiers[0]
			if id0.Type == "" || id0.Name == "" || id0.Value == "" {
				t.Errorf("vulnerabilities[%d].identifiers[0] missing type/name/value: %+v", i, id0)
			}
			if id0.Type != "crev_rule_id" {
				t.Errorf("vulnerabilities[%d].identifiers[0].type = %q, want crev_rule_id", i, id0.Type)
			}
			if id0.Name != findings[i].RuleID || id0.Value != findings[i].RuleID {
				t.Errorf("vulnerabilities[%d].identifiers[0] name/value = %q/%q, want rule id %q",
					i, id0.Name, id0.Value, findings[i].RuleID)
			}
		}
		if v.Location.File == "" {
			t.Errorf("vulnerabilities[%d].location.file is empty", i)
		}
		if v.Location.StartLine < 1 {
			t.Errorf("vulnerabilities[%d].location.start_line = %v, want >= 1", i, v.Location.StartLine)
		}
		if _, ok := allowed[v.Severity]; !ok {
			t.Errorf("vulnerabilities[%d].severity = %q, want Info|Unknown|Low|Medium|High|Critical", i, v.Severity)
		}
		if v.Severity != tc.want {
			t.Errorf("severity %s → %q, want %q", tc.in, v.Severity, tc.want)
		}
	}
}

func TestSASTCWEIdentifierFromNumericAndPrefixed(t *testing.T) {
	cases := []struct {
		cwe, name, value string
	}{
		{"119", "CWE-119", "119"},
		{"CWE-79", "CWE-79", "79"},
	}
	for _, tc := range cases {
		f := testFinding("buf", "a.c", "overflow", model.SeverityMajor, 10)
		f.CWE = tc.cwe
		doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt, Findings: []model.Finding{f}}, "15.2.1")
		v := doc.Vulnerabilities[0]
		if len(v.Identifiers) != 2 {
			t.Fatalf("CWE %q: identifiers len = %d, want 2", tc.cwe, len(v.Identifiers))
		}
		cwe := v.Identifiers[1]
		if cwe.Type != "cwe" {
			t.Errorf("CWE %q: type = %q, want cwe", tc.cwe, cwe.Type)
		}
		if cwe.Name != tc.name {
			t.Errorf("CWE %q: name = %q, want %q", tc.cwe, cwe.Name, tc.name)
		}
		if cwe.Value != tc.value {
			t.Errorf("CWE %q: value = %q, want %q", tc.cwe, cwe.Value, tc.value)
		}
		wantURL := "https://cwe.mitre.org/data/definitions/" + tc.value + ".html"
		if cwe.URL != wantURL {
			t.Errorf("CWE %q: url = %q, want %q", tc.cwe, cwe.URL, wantURL)
		}
	}
}

func TestSASTMalformedCWEIsSkipped(t *testing.T) {
	f := testFinding("r", "a.go", "t", model.SeverityInfo, 1)
	f.CWE = "not-a-cwe"
	doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt, Findings: []model.Finding{f}}, "15.2.1")
	ids := doc.Vulnerabilities[0].Identifiers
	if len(ids) != 1 {
		t.Fatalf("identifiers len = %d, want 1 (malformed CWE skipped)", len(ids))
	}
	if ids[0].Type == "cwe" {
		t.Errorf("emitted a cwe identifier for malformed value %q", f.CWE)
	}
}

func TestSASTVulnerabilityIDIsStableUUID(t *testing.T) {
	r := &Report{
		GeneratedAt: sastGeneratedAt,
		Findings: []model.Finding{
			testFinding("r", "a.go", "t", model.SeverityInfo, 4),
		},
	}
	a := mustSAST(t, r, "15.2.1")
	b := mustSAST(t, r, "15.2.1")
	id := a.Vulnerabilities[0].ID
	if id != b.Vulnerabilities[0].ID {
		t.Errorf("id not stable: %q vs %q", id, b.Vulnerabilities[0].ID)
	}
	fp := r.Findings[0].Fingerprint
	want := fp[:8] + "-" + fp[8:12] + "-" + fp[12:16] + "-" + fp[16:20] + "-" + fp[20:32]
	if id != want {
		t.Errorf("id = %q, want first 32 hex of fingerprint formatted as UUID %q", id, want)
	}
}

func TestSASTShortFingerprintHashesBeforeUUID(t *testing.T) {
	f := testFinding("r", "a.go", "t", model.SeverityInfo, 1)
	f.Fingerprint = "abc"
	doc := mustSAST(t, &Report{GeneratedAt: sastGeneratedAt, Findings: []model.Finding{f}}, "15.2.1")
	sum := sha256.Sum256([]byte("abc"))
	h := hex.EncodeToString(sum[:])
	want := h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
	if doc.Vulnerabilities[0].ID != want {
		t.Errorf("id = %q, want SHA-256 of short fingerprint formatted as UUID %q", doc.Vulnerabilities[0].ID, want)
	}
	if !uuidShape.MatchString(doc.Vulnerabilities[0].ID) {
		t.Errorf("id = %q is not UUID-shaped", doc.Vulnerabilities[0].ID)
	}
}

func TestSASTEmitsEndLineWhenFindingEndLineIsZero(t *testing.T) {
	f := testFinding("r", "a.go", "t", model.SeverityInfo, 4)
	f.EndLine = 0
	raw, err := SAST(&Report{GeneratedAt: sastGeneratedAt, Findings: []model.Finding{f}}, "15.2.1")
	if err != nil {
		t.Fatalf("SAST: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	vulns, ok := parsed["vulnerabilities"].([]any)
	if !ok || len(vulns) != 1 {
		t.Fatalf("vulnerabilities = %v, want one object", parsed["vulnerabilities"])
	}
	v, ok := vulns[0].(map[string]any)
	if !ok {
		t.Fatalf("vulnerability type %T", vulns[0])
	}
	loc, ok := v["location"].(map[string]any)
	if !ok {
		t.Fatalf("location type %T", v["location"])
	}
	end, ok := loc["end_line"]
	if !ok {
		t.Fatal("location.end_line omitted when Finding.EndLine is 0")
	}
	n, ok := end.(float64)
	if !ok {
		t.Fatalf("end_line type %T, want number", end)
	}
	if n < 1 {
		t.Errorf("end_line = %v, want >= 1 (schema minimum if present)", n)
	}
	if n != 4 {
		t.Errorf("end_line = %v, want start_line 4 when Finding.EndLine is 0", n)
	}
}

func TestSASTFirstByteIsObjectNoBOM(t *testing.T) {
	raw, err := SAST(&Report{GeneratedAt: sastGeneratedAt}, "15.2.1")
	if err != nil {
		t.Fatalf("SAST: %v", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		t.Errorf("first byte = %q, want '{' (no BOM)", firstByte(raw))
	}
}

func TestSASTEmptyVulnerabilitiesIsArrayNotNull(t *testing.T) {
	raw, err := SAST(&Report{GeneratedAt: sastGeneratedAt}, "15.2.1")
	if err != nil {
		t.Fatalf("SAST: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	v, ok := parsed["vulnerabilities"]
	if !ok {
		t.Fatal("vulnerabilities missing")
	}
	if v == nil {
		t.Fatal("vulnerabilities is null, want []")
	}
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("vulnerabilities type %T, want array", v)
	}
	if len(arr) != 0 {
		t.Errorf("len(vulnerabilities) = %d, want 0", len(arr))
	}
}

func assertDecodedTool(t *testing.T, field string, tool decodedTool) {
	t.Helper()
	if tool.ID != "crev" {
		t.Errorf("scan.%s.id = %q, want crev", field, tool.ID)
	}
	if tool.Name != "crev" {
		t.Errorf("scan.%s.name = %q, want crev", field, tool.Name)
	}
	if tool.Version != version.Version {
		t.Errorf("scan.%s.version = %q, want %q", field, tool.Version, version.Version)
	}
	if tool.Vendor.Name != "crev" {
		t.Errorf("scan.%s.vendor.name = %q, want crev", field, tool.Vendor.Name)
	}
}

func TestSASTIncompleteRunEmitsHonestyVulnerability(t *testing.T) {
	r := &Report{
		GeneratedAt:     sastGeneratedAt,
		Degraded:        true,
		Incomplete:      true,
		PassesPlanned:   2,
		PassesCompleted: 0,
	}
	doc := mustSAST(t, r, "15.2.1")
	if doc.Scan.Status != "success" {
		t.Errorf("scan.status = %q, want success so GitLab still ingests", doc.Scan.Status)
	}
	if len(doc.Scan.Messages) != 1 {
		t.Fatalf("scan.messages = %+v, want one warn so the scan object is honest", doc.Scan.Messages)
	}
	if doc.Scan.Messages[0].Level != "warn" {
		t.Errorf("scan.messages[0].level = %q, want warn", doc.Scan.Messages[0].Level)
	}
	if !strings.Contains(strings.ToLower(doc.Scan.Messages[0].Value), "not a clean review") {
		t.Errorf("scan.messages[0].value = %q, want honesty text", doc.Scan.Messages[0].Value)
	}
	if len(doc.Vulnerabilities) == 0 {
		t.Fatal("incomplete run rendered no vulnerabilities; looks like a clean scan")
	}
	found := false
	for _, v := range doc.Vulnerabilities {
		if v.ID == "" || len(v.Identifiers) == 0 {
			t.Errorf("honesty vuln missing required fields: %+v", v)
		}
		for _, id := range v.Identifiers {
			if id.Value == HonestyIncompleteRuleID {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("want identifier %s, got %+v", HonestyIncompleteRuleID, doc.Vulnerabilities)
	}
}

func mustSAST(t *testing.T, r *Report, schema string) decodedSAST {
	t.Helper()
	raw, err := SAST(r, schema)
	if err != nil {
		t.Fatalf("SAST: %v", err)
	}
	var doc decodedSAST
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, raw)
	}
	return doc
}
