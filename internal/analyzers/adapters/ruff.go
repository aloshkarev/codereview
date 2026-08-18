package adapters

import (
	"encoding/json"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const ruffTool = "ruff"

type ruffIssue struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Filename string `json:"filename"`
	Location struct {
		Row    int `json:"row"`
		Column int `json:"column"`
	} `json:"location"`
	EndLocation struct {
		Row    int `json:"row"`
		Column int `json:"column"`
	} `json:"end_location"`
	URL string `json:"url"`
}

func Ruff(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	var issues []ruffIssue
	if err := json.Unmarshal(payload(stdout, stderr, preferStdout), &issues); err != nil {
		return nil, wrapFormat("ruff", err)
	}
	out := make([]model.Finding, 0, len(issues))
	for _, issue := range issues {
		f, keep := analyzerFinding(
			ruffTool, issue.Code, issue.Filename, issue.Message,
			issue.Location.Row, issue.EndLocation.Row, model.SeverityMinor, req,
		)
		out = appendFinding(out, f, keep)
	}
	return out, nil
}
