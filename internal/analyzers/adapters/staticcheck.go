package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const staticcheckTool = "staticcheck"

type staticcheckIssue struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Location struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Column int    `json:"column"`
	} `json:"location"`
	End struct {
		File string `json:"file"`
		Line int    `json:"line"`
	} `json:"end"`
	Message string `json:"message"`
}

func Staticcheck(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStdout)
	var out []model.Finding
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var issue staticcheckIssue
		if err := json.Unmarshal(line, &issue); err != nil {
			skipLine("staticcheck-json", string(line))
			continue
		}
		endLine := issue.End.Line
		f, keep := analyzerFinding(
			staticcheckTool, issue.Code, issue.Location.File, issue.Message,
			issue.Location.Line, endLine, mapToolLevel(issue.Severity), req,
		)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("staticcheck-json", err)
	}
	return out, nil
}
