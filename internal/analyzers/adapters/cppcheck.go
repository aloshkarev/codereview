package adapters

import (
	"encoding/xml"
	"log/slog"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

const cppcheckTool = "cppcheck"

type cppcheckResults struct {
	XMLName xml.Name        `xml:"results"`
	Errors  []cppcheckError `xml:"errors>error"`
}

type cppcheckBareErrors struct {
	XMLName xml.Name        `xml:"errors"`
	Errors  []cppcheckError `xml:"error"`
}

type cppcheckError struct {
	ID        string             `xml:"id,attr"`
	Severity  string             `xml:"severity,attr"`
	Msg       string             `xml:"msg,attr"`
	Verbose   string             `xml:"verbose,attr"`
	CWE       string             `xml:"cwe,attr"`
	Locations []cppcheckLocation `xml:"location"`
}

type cppcheckLocation struct {
	File   string `xml:"file,attr"`
	Line   int    `xml:"line,attr"`
	Column int    `xml:"column,attr"`
}

func Cppcheck(stdout, stderr []byte, req analyzers.Request) ([]model.Finding, error) {
	data := payload(stdout, stderr, preferStderr)
	errors, err := decodeCppcheck(data)
	if err != nil {
		return nil, wrapFormat("cppcheck", err)
	}
	out := make([]model.Finding, 0, len(errors))
	for _, e := range errors {
		if len(e.Locations) == 0 {
			slog.Default().Debug("dropping cppcheck error with no location", "id", e.ID)
			continue
		}
		path := e.Locations[0].File
		line := e.Locations[0].Line
		msg := e.Verbose
		if msg == "" {
			msg = e.Msg
		}
		f, keep := makeFinding(findingOpts{
			Tool:       cppcheckTool,
			NativeRule: e.ID,
			Path:       path,
			Message:    msg,
			Title:      e.Msg,
			Line:       line,
			EndLine:    0,
			Severity:   mapToolLevel(e.Severity),
			CWE:        e.CWE,
			Req:        req,
		})
		out = appendFinding(out, f, keep)
	}
	return out, nil
}

func decodeCppcheck(data []byte) ([]cppcheckError, error) {
	var wrapped cppcheckResults
	if err := xml.Unmarshal(data, &wrapped); err == nil {
		return wrapped.Errors, nil
	}
	var bare cppcheckBareErrors
	if err := xml.Unmarshal(data, &bare); err != nil {
		return nil, err
	}
	return bare.Errors, nil
}
