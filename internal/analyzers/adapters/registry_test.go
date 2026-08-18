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
		"clang-format-diff",
		"rustfmt-diff",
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

	clangParse, ok := Registry()["clang-format-diff"]
	if !ok {
		t.Fatal("Registry missing clang-format-diff")
	}
	clangGot := parseOrFatal(t, clangParse, fixture(t, "clang-format.diff"), nil)
	if len(clangGot) == 0 {
		t.Fatal("clang-format-diff: no findings")
	}
	if clangGot[0].Tool != "clang-format" {
		t.Errorf("clang-format-diff Tool = %q, want clang-format", clangGot[0].Tool)
	}
	if clangGot[0].RuleID != "clang-format.format" {
		t.Errorf("clang-format-diff RuleID = %q, want clang-format.format", clangGot[0].RuleID)
	}

	rustParse, ok := Registry()["rustfmt-diff"]
	if !ok {
		t.Fatal("Registry missing rustfmt-diff")
	}
	rustGot := parseOrFatal(t, rustParse, fixture(t, "rustfmt.diff"), nil)
	if len(rustGot) == 0 {
		t.Fatal("rustfmt-diff: no findings")
	}
	if rustGot[0].Tool != "rustfmt" {
		t.Errorf("rustfmt-diff Tool = %q, want rustfmt", rustGot[0].Tool)
	}
	if rustGot[0].RuleID != "rustfmt.format" {
		t.Errorf("rustfmt-diff RuleID = %q, want rustfmt.format", rustGot[0].RuleID)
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
