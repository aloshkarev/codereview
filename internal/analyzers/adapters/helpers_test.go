package adapters

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	p := filepath.Join(filepath.Dir(file), "..", "..", "..", "test", "testdata", "analyzers", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func testReq() analyzers.Request {
	return analyzers.Request{RepoRoot: "/tmp/crev-repo"}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func wantFinding(tool, nativeRule, path, message string, line, endLine int, sev model.Severity) model.Finding {
	ruleID := tool + "." + nativeRule
	title := message
	if r := []rune(title); len(r) > 120 {
		title = string(r[:120])
	}
	return model.Finding{
		RuleID:      ruleID,
		Category:    "analyzer",
		Title:       title,
		Description: message,
		Severity:    sev,
		Confidence:  1.0,
		Origin:      model.OriginAnalyzer,
		Tool:        tool,
		Path:        path,
		Line:        line,
		EndLine:     endLine,
		Fingerprint: model.ComputeFingerprint(ruleID, path, message),
	}
}

func assertFinding(t *testing.T, got, want model.Finding) {
	t.Helper()
	if got.RuleID != want.RuleID {
		t.Errorf("RuleID = %q, want %q", got.RuleID, want.RuleID)
	}
	if got.Tool != want.Tool {
		t.Errorf("Tool = %q, want %q", got.Tool, want.Tool)
	}
	if got.Path != want.Path {
		t.Errorf("Path = %q, want %q", got.Path, want.Path)
	}
	if got.Line != want.Line {
		t.Errorf("Line = %d, want %d", got.Line, want.Line)
	}
	if got.EndLine != want.EndLine {
		t.Errorf("EndLine = %d, want %d", got.EndLine, want.EndLine)
	}
	if got.Severity != want.Severity {
		t.Errorf("Severity = %q, want %q", got.Severity, want.Severity)
	}
	if got.Title != want.Title {
		t.Errorf("Title = %q, want %q", got.Title, want.Title)
	}
	if got.Description != want.Description {
		t.Errorf("Description = %q, want %q", got.Description, want.Description)
	}
	if got.Origin != model.OriginAnalyzer {
		t.Errorf("Origin = %q, want %q", got.Origin, model.OriginAnalyzer)
	}
	if got.Category != "analyzer" {
		t.Errorf("Category = %q, want %q", got.Category, "analyzer")
	}
	if got.Confidence != 1.0 {
		t.Errorf("Confidence = %v, want 1.0", got.Confidence)
	}
	if got.Fingerprint == "" {
		t.Error("Fingerprint is empty")
	}
	if got.Fingerprint != want.Fingerprint {
		t.Errorf("Fingerprint = %q, want %q", got.Fingerprint, want.Fingerprint)
	}
}

func parseOrFatal(t *testing.T, parse analyzers.OutputParser, stdout, stderr []byte) []model.Finding {
	t.Helper()
	got, err := parse(stdout, stderr, testReq())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return got
}
