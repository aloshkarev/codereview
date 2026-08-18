package adapters

import (
	"bufio"
	"bytes"
	"regexp"
	"strconv"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const goVetTool = "go-vet"

// path:line[:column]: message — column is optional. go vet writes this on stderr.
var govetLine = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?: (.+)$`)

func GoVet(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStdout)
	var out []model.Finding
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		trimmed := bytes.TrimSpace([]byte(line))
		if len(trimmed) == 0 {
			continue
		}
		if len(trimmed) > 0 && trimmed[0] == '#' {
			continue
		}
		m := govetLine.FindStringSubmatch(string(trimmed))
		if m == nil {
			if !looksIndented(line) {
				skipLine("govet-text", line)
			}
			continue
		}
		lineNo, err := strconv.Atoi(m[2])
		if err != nil {
			skipLine("govet-text", line)
			continue
		}
		f, keep := analyzerFinding(goVetTool, "", m[1], m[4], lineNo, 0, model.SeverityMinor, req)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("govet-text", err)
	}
	return out, nil
}
