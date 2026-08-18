package adapters

import (
	"bufio"
	"bytes"
	"log/slog"
	"regexp"
	"strconv"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const clangTidyTool = "clang-tidy"

var clangTidyLine = regexp.MustCompile(`^(.+):(\d+):(\d+): (warning|error|note|remark): (.+) \[([^\]]+)\]\s*$`)

func ClangTidy(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStdout)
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
		level := m[4]
		if level == "note" || level == "remark" {
			if len(out) == 0 {
				slog.Default().Debug("skipping clang-tidy note with no preceding finding", "line", line)
				continue
			}
			// Notes are related locations for the preceding diagnostic, not a second check.
			out[len(out)-1].Description += "\n" + m[1] + ":" + m[2] + ": " + m[5]
			continue
		}
		f, keep := analyzerFinding(
			clangTidyTool, m[6], m[1], m[5], lineNo, 0, mapToolLevel(level), req,
		)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("clang-tidy-text", err)
	}
	return out, nil
}
