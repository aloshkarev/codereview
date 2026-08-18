package adapters

import (
	"bytes"
	"strings"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/vcs/gitdiff"
)

// FormatDiff returns a parser that turns a unified formatting diff into one
// finding per hunk. The closed-over tool name becomes Finding.Tool and the
// rule id <tool>.format. Registry() binds this to the generic name "format";
// callers that need clang-format vs rustfmt to be distinguishable must call
// FormatDiff with the analyzer name, because ParserRegistry is keyed by format
// and FromConfig cannot disambiguate two analyzers that share format-diff.
func FormatDiff(tool string) analyzers.OutputParser {
	if tool == "" {
		tool = "format"
	}
	return func(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
		data := payload(stdout, stderr)
		files, err := gitdiff.ParseUnified(bytes.NewReader(data))
		if err != nil {
			return nil, wrapFormat("format-diff", err)
		}
		var out []model.Finding
		for _, fc := range files {
			path := fc.NewPath
			if path == "" {
				path = fc.OldPath
			}
			for _, h := range fc.Hunks {
				f, keep := makeFinding(findingOpts{
					Tool:       tool,
					NativeRule: "format",
					Path:       path,
					Message:    formatDiffMessage,
					Line:       h.NewStart,
					EndLine:    0,
					Severity:   model.SeverityInfo,
					Suggestion: renderHunk(h),
					Req:        req,
				})
				out = appendFinding(out, f, keep)
			}
		}
		return out, nil
	}
}

func renderHunk(h model.Hunk) string {
	lines := make([]string, 0, 1+len(h.Lines))
	lines = append(lines, h.Header)
	for _, ln := range h.Lines {
		prefix := " "
		switch ln.Kind {
		case model.LineAdded:
			prefix = "+"
		case model.LineRemoved:
			prefix = "-"
		}
		lines = append(lines, prefix+ln.Text)
	}
	return strings.Join(lines, "\n")
}
