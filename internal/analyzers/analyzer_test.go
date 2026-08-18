package analyzers

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

func testLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func identParser(stdout, _ []byte, _ Request) ([]model.Finding, error) {
	if len(stdout) == 0 {
		return nil, nil
	}
	return []model.Finding{{
		Title:  strings.TrimSpace(string(stdout)),
		Origin: model.OriginAnalyzer,
		Tool:   "test",
	}}, nil
}

func testRegistry() ParserRegistry {
	return ParserRegistry{"test": identParser}
}

func TestFromConfigRejectsUnknownFormat(t *testing.T) {
	_, err := FromConfig([]config.Analyzer{{
		Name:    "semgrep",
		Command: "true",
		Format:  "no-such-format",
	}}, testRegistry(), testLog())
	if err == nil {
		t.Fatal("FromConfig: expected error for unknown format")
	}
	msg := err.Error()
	if !strings.Contains(msg, "no-such-format") {
		t.Errorf("error %q: want format name", msg)
	}
	if !strings.Contains(msg, "semgrep") {
		t.Errorf("error %q: want analyzer name", msg)
	}
}

func TestFromConfigBuildsAnalyzers(t *testing.T) {
	as, err := FromConfig([]config.Analyzer{
		{Name: "govet", Command: "true", Format: "test", Languages: []string{"go"}},
		{Name: "ruff", Command: "true", Format: "test", Languages: []string{"python"}},
	}, testRegistry(), testLog())
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if len(as) != 2 {
		t.Fatalf("len = %d, want 2", len(as))
	}
	if as[0].Name() != "govet" || as[1].Name() != "ruff" {
		t.Errorf("names = %q, %q", as[0].Name(), as[1].Name())
	}
}

func TestSupportsEmptyLanguagesMatchesAll(t *testing.T) {
	as, err := FromConfig([]config.Analyzer{{
		Name:    "all",
		Command: "true",
		Format:  "test",
	}}, testRegistry(), testLog())
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	a := as[0]
	for _, lang := range []model.Language{model.LangC, model.LangGo, model.LangPython, model.LangOther} {
		if !a.Supports(lang) {
			t.Errorf("Supports(%q) = false, want true", lang)
		}
	}
}

func TestSupportsListedLanguages(t *testing.T) {
	as, err := FromConfig([]config.Analyzer{{
		Name:      "govet",
		Command:   "true",
		Format:    "test",
		Languages: []string{"go"},
	}}, testRegistry(), testLog())
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	a := as[0]
	if !a.Supports(model.LangGo) {
		t.Error("Supports(go) = false, want true")
	}
	if a.Supports(model.LangPython) {
		t.Error("Supports(python) = true, want false")
	}
}
