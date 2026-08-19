package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
)

func TestReportCLIUnknownFormat(t *testing.T) {
	root := newRoot()
	root.SetArgs([]string{"report", "x.json", "--format", "xml"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "xml") {
		t.Fatalf("unknown format: %v", err)
	}
	ee, ok := err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("unknown format exit: %v", err)
	}
}

func TestReportCLIRejectsMalformedAndEmpty(t *testing.T) {
	dir := t.TempDir()
	trunc := filepath.Join(dir, "trunc.json")
	if err := os.WriteFile(trunc, []byte(`{"findings":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	root := newRoot()
	root.SetArgs([]string{"report", trunc, "--format", "markdown"})
	err := root.Execute()
	if err == nil {
		t.Fatal("truncated JSON succeeded")
	}
	ee, ok := err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("truncated exit: %v", err)
	}

	root = newRoot()
	root.SetArgs([]string{"report", empty, "--format", "markdown"})
	err = root.Execute()
	if err == nil || !strings.Contains(err.Error(), "findings") {
		t.Fatalf("{} : %v", err)
	}
	ee, ok = err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("{} exit: %v", err)
	}
}

func TestReportCLIMarkdownOut(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "rep.json")
	raw, err := report.EncodeJSON(&report.Report{
		Findings: []model.Finding{{
			RuleID: "r", Title: "t", Path: "a.go", Line: 1, Severity: model.SeverityMinor,
			Fingerprint: "fp",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.md")
	root := newRoot()
	root.SetArgs([]string{"report", in, "--format", "markdown", "--out", out})
	if err := root.Execute(); err != nil {
		t.Fatalf("report: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "crev review") || !strings.Contains(string(got), "a.go") {
		t.Fatalf("markdown out:\n%s", got)
	}
}

func TestReportCLISASTHonoursConfiguredSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "crev.yaml")
	cfg := []byte("llm:\n  base_url: http://127.0.0.1:8000/v1\n  timeout: 120s\npublish:\n  artifacts:\n    sast_schema_version: \"16.0.0\"\n")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "rep.json")
	raw, err := report.EncodeJSON(&report.Report{
		GeneratedAt: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC),
		Findings: []model.Finding{{
			RuleID: "r", Title: "t", Path: "a.go", Line: 1, Severity: model.SeverityMinor,
			Fingerprint: "fp",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "sast.json")
	root := newRoot()
	root.SetArgs([]string{"--config", cfgPath, "report", in, "--format", "sast", "--out", out})
	if err := root.Execute(); err != nil {
		t.Fatalf("report sast: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, got)
	}
	if doc.Version != "16.0.0" {
		t.Fatalf("sast schema version = %q, want 16.0.0 from config (not the hardcoded 15.2.1)", doc.Version)
	}
}
