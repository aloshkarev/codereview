package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const mypyTool = "mypy"

type mypyIssue struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Code     string `json:"code"`
}

func Mypy(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStdout)
	var out []model.Finding
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var issue mypyIssue
		if err := json.Unmarshal(line, &issue); err != nil {
			skipLine("mypy-json", string(line))
			continue
		}
		f, keep := analyzerFinding(
			mypyTool, issue.Code, issue.File, issue.Message,
			issue.Line, 0, mapToolLevel(issue.Severity), req,
		)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("mypy-json", err)
	}
	return out, nil
}
