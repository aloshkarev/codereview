package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const clippyTool = "clippy"

type cargoMessage struct {
	Reason  string       `json:"reason"`
	Message rustcMessage `json:"message"`
}

type rustcMessage struct {
	Code    *rustcCode  `json:"code"`
	Level   string      `json:"level"`
	Message string      `json:"message"`
	Spans   []rustcSpan `json:"spans"`
}

type rustcCode struct {
	Code string `json:"code"`
}

type rustcSpan struct {
	FileName    string `json:"file_name"`
	LineStart   int    `json:"line_start"`
	LineEnd     int    `json:"line_end"`
	ColumnStart int    `json:"column_start"`
	IsPrimary   bool   `json:"is_primary"`
}

func Clippy(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStdout)
	var out []model.Finding
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg cargoMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			skipLine("clippy-json", string(line))
			continue
		}
		if msg.Reason != "compiler-message" {
			continue
		}
		span, ok := primarySpan(msg.Message.Spans)
		if !ok {
			continue
		}
		native := ""
		if msg.Message.Code != nil {
			native = msg.Message.Code.Code
		}
		f, keep := analyzerFinding(
			clippyTool, native, span.FileName, msg.Message.Message,
			span.LineStart, span.LineEnd, mapToolLevel(msg.Message.Level), req,
		)
		out = appendFinding(out, f, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, wrapFormat("clippy-json", err)
	}
	return out, nil
}

func primarySpan(spans []rustcSpan) (rustcSpan, bool) {
	for _, s := range spans {
		if s.IsPrimary {
			return s, true
		}
	}
	if len(spans) > 0 {
		return spans[0], true
	}
	return rustcSpan{}, false
}
