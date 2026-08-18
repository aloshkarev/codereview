package adapters

import (
	"bufio"
	"bytes"
	"regexp"
	"strconv"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const clangTidyTool = "clang-tidy"

var clangTidyLine = regexp.MustCompile(`^(.+):(\d+):(\d+): (warning|error|note|remark): (.+) \[([^\]]+)\]\s*$`)

func ClangTidy(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr)
	var out []model.Finding
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if len(bytes.TrimSpace([]byte(line))) == 0 {
			continue
		}
		m := clangTidyLine.FindStringSubmatch(line)
		if m == nil {
			if !looksIndented(line) {
				skipLine("clang-tidy-text", line)
			}
			continue
		}
		lineNo, err := strconv.Atoi(m[2])
		if err != nil {
			skipLine("clang-tidy-text", line)
			continue
		}
		f, keep := analyzerFinding(
			clangTidyTool, m[6], m[1], m[5], lineNo, 0, mapToolLevel(m[4]), req,
		)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("clang-tidy-text", err)
	}
	return out, nil
}
