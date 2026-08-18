package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/analyzers"
)

func TestRegistryKeys(t *testing.T) {
	reg := Registry()
	want := []string{
		"sarif",
		"clippy-json",
		"govet-text",
		"golangci-lint-json",
		"staticcheck-json",
		"ruff-json",
		"mypy-json",
		"clang-tidy-text",
		"cppcheck-xml",
		"format-diff",
	}
	for _, k := range want {
		if _, ok := reg[k]; !ok {
			t.Errorf("Registry missing key %q", k)
		}
	}
	if len(reg) != len(want) {
		t.Errorf("Registry has %d keys, want %d", len(reg), len(want))
	}
}

func TestRegistryFormatDiffUsesGenericTool(t *testing.T) {
	parse, ok := Registry()["format-diff"]
	if !ok {
		t.Fatal("Registry missing format-diff")
	}
	got := parseOrFatal(t, parse, fixture(t, "clang-format.diff"), nil)
	if len(got) == 0 {
		t.Fatal("no findings")
	}
	if got[0].Tool != "format" {
		t.Errorf("Registry format-diff Tool = %q, want %q", got[0].Tool, "format")
	}
	if got[0].RuleID != "format.format" {
		t.Errorf("Registry format-diff RuleID = %q, want format.format", got[0].RuleID)
	}
}

func TestMalformedWholeDocumentNamesFormat(t *testing.T) {
	cases := []struct {
		format string
		parse  analyzers.OutputParser
	}{
		{"golangci-lint", GolangCILint},
		{"ruff", Ruff},
		{"cppcheck", Cppcheck},
	}
	bad := []byte(`{"not": "valid for this format"`)
	for _, tc := range cases {
		_, err := tc.parse(bad, nil, testReq())
		if err == nil {
			t.Errorf("%s: expected error for malformed input", tc.format)
			continue
		}
		if !strings.Contains(err.Error(), tc.format) {
			t.Errorf("error %q: want format name %q", err.Error(), tc.format)
		}
	}
}
