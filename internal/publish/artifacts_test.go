package publish

import (
	"os"
	"path/filepath"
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
}
