package adapters

import (
	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/analyzers/sarif"
	"gitlab.local/tools/codereview/internal/model"
)

func Registry() analyzers.ParserRegistry {
	return analyzers.ParserRegistry{
		"sarif":              ParseSARIF,
		"clippy-json":        Clippy,
		"govet-text":         GoVet,
		"golangci-lint-json": GolangCILint,
		"staticcheck-json":   Staticcheck,
		"ruff-json":          Ruff,
		"mypy-json":          Mypy,
		"clang-tidy-text":    ClangTidy,
		"cppcheck-xml":       Cppcheck,
		"format-diff":        FormatDiff("format"),
		"clang-format-diff":  FormatDiff("clang-format"),
		"rustfmt-diff":       FormatDiff("rustfmt"),
	}
}

func ParseSARIF(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	doc, err := sarif.Decode(payload(stdout, stderr, preferStdout))
	if err != nil {
		return nil, err
	}
	diags, err := sarif.Diagnostics(doc)
	if err != nil {
		return nil, wrapFormat("sarif", err)
	}
	out := make([]model.Finding, 0, len(diags))
	for _, d := range diags {
		tool := d.Tool
		if tool == "" {
			tool = "sarif"
		}
		f, keep := analyzerFinding(tool, d.RuleID, d.Path, d.Message, d.Line, d.EndLine, mapToolLevel(d.Level), req)
		out = appendFinding(out, f, keep)
	}
	return out, nil
}
