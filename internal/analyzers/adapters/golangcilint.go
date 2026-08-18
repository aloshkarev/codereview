package adapters

import (
	"encoding/json"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const golangciTool = "golangci-lint"

type golangciReport struct {
	Issues []golangciIssue `json:"Issues"`
}

type golangciIssue struct {
	FromLinter string `json:"FromLinter"`
	Text       string `json:"Text"`
	Severity   string `json:"Severity"`
	Pos        struct {
		Filename string `json:"Filename"`
		Line     int    `json:"Line"`
		Column   int    `json:"Column"`
	} `json:"Pos"`
}

func GolangCILint(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	var report golangciReport
	if err := json.Unmarshal(payload(stdout, stderr, preferStdout), &report); err != nil {
		return nil, wrapFormat("golangci-lint", err)
	}
	out := make([]model.Finding, 0, len(report.Issues))
	for _, issue := range report.Issues {
		f, keep := analyzerFinding(
			golangciTool, issue.FromLinter, issue.Pos.Filename, issue.Text,
			issue.Pos.Line, 0, model.SeverityMinor, req,
		)
		out = appendFinding(out, f, keep)
	}
	return out, nil
}
