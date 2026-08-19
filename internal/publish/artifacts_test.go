package publish

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
)

func TestWriteArtifactsCreatesDirectoryAndFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	rep := &report.Report{
		GeneratedAt: time.Date(2026, 8, 19, 0, 0, 0, 0, time.UTC),
		ToolVersion: "test",
		Findings: []model.Finding{{
			RuleID:      "r1",
			Title:       "t",
			Description: "d",
			Severity:    model.SeverityMinor,
			Path:        "a.go",
			Line:        1,
			Fingerprint: "fp1",
		}},
	}
	written, err := WriteArtifacts(rep, config.Artifacts{
		Dir:               dir,
		CodeQuality:       "cq.json",
		SAST:              "sast.json",
		Markdown:          "r.md",
		SASTSchemaVersion: "15.2.1",
	})
	if err != nil {
		t.Fatalf("WriteArtifacts: %v", err)
	}
	if len(written) != 3 {
		t.Fatalf("written = %v, want 3 paths", written)
	}
	for _, p := range written {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if len(b) == 0 {
			t.Errorf("%s is empty", p)
		}
	}

	cqPath := filepath.Join(dir, "cq.json")
	raw, err := os.ReadFile(cqPath)
	if err != nil {
		t.Fatalf("read cq: %v", err)
	}
	if len(raw) == 0 || raw[0] != '[' {
		t.Fatalf("code quality must be a JSON array, got %q", raw)
	}
	var issues []map[string]any
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("code quality json: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("code quality issues = %d, want 1", len(issues))
	}
	for _, key := range []string{"description", "check_name", "fingerprint", "severity"} {
		s, _ := issues[0][key].(string)
		if s == "" {
			t.Errorf("code quality %s is empty", key)
		}
	}
	if issues[0]["check_name"] != "r1" {
		t.Errorf("check_name = %v, want r1", issues[0]["check_name"])
	}
	if issues[0]["fingerprint"] != "fp1" {
		t.Errorf("fingerprint = %v, want fp1", issues[0]["fingerprint"])
	}

	md, err := os.ReadFile(filepath.Join(dir, "r.md"))
	if err != nil {
		t.Fatalf("read markdown: %v", err)
	}
	if !strings.Contains(string(md), "t") || !strings.Contains(string(md), "a.go") {
		t.Errorf("markdown missing finding: %s", md)
	}
}
