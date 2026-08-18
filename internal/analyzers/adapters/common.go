package adapters

import (
	"bytes"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

// Fingerprints use the diagnostic message rather than file contents: adapters
// never receive the source, and ComputeFingerprint is already independent of
// line numbers. That is the stability the store and Code Quality report need.
const (
	categoryAnalyzer  = "analyzer"
	noLineNote        = " (the tool reported no line)"
	formatDiffMessage = "formatting difference"
	titleRuneLimit    = 120
	slugRuneLimit     = 60
	fallbackRuleSlug  = "unknown"
)

type findingOpts struct {
	Tool       string
	NativeRule string
	Path       string
	Message    string
	Title      string
	Line       int
	EndLine    int
	Severity   model.Severity
	CWE        string
	Suggestion string
	Req        analyzers.Request
}

// payloadStream names which of stdout/stderr holds the machine-readable
// report. The other stream is used only when the preferred one is empty.
// Never parse both: a silent second attempt hides a misconfigured tool.
type payloadStream int

const (
	preferStdout payloadStream = iota
	preferStderr
)

func payload(stdout, stderr []byte, prefer payloadStream) []byte {
	primary, fallback := stdout, stderr
	if prefer == preferStderr {
		primary, fallback = stderr, stdout
	}
	if len(bytes.TrimSpace(primary)) > 0 {
		return primary
	}
	return fallback
}

func slugRuleID(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	out = truncateRunes(out, slugRuneLimit)
	out = strings.TrimRight(out, "-")
	if out == "" {
		return fallbackRuleSlug
	}
	return out
}

func truncateTitle(s string) string {
	return truncateRunes(s, titleRuneLimit)
}

func truncateRunes(s string, n int) string {
	if n <= 0 || s == "" {
		return s
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func relativizePath(p, repoRoot string) (string, bool) {
	p = filepath.Clean(p)
	if repoRoot != "" && filepath.IsAbs(p) {
		root := filepath.Clean(repoRoot)
		rel, err := filepath.Rel(root, p)
		if err != nil {
			slog.Default().Debug("dropping finding with unrelativisable path", "path", p, "err", err)
			return "", false
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			slog.Default().Debug("dropping finding outside repository root", "path", p, "root", root)
			return "", false
		}
		p = rel
	}
	p = filepath.ToSlash(p)
	p = strings.TrimPrefix(p, "./")
	if p == ".." || strings.HasPrefix(p, "../") {
		slog.Default().Debug("dropping finding outside repository root", "path", p, "root", repoRoot)
		return "", false
	}
	return p, true
}

func mapToolLevel(level string) model.Severity {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error":
		return model.SeverityMajor
	case "warning":
		return model.SeverityMinor
	case "note", "none", "info", "information", "style", "performance", "portability", "remark":
		return model.SeverityInfo
	default:
		return model.SeverityMinor
	}
}

func analyzerFinding(tool, nativeRule, path, message string, line, endLine int, sev model.Severity, req analyzers.Request) (model.Finding, bool) {
	return makeFinding(findingOpts{
		Tool:       tool,
		NativeRule: nativeRule,
		Path:       path,
		Message:    message,
		Line:       line,
		EndLine:    endLine,
		Severity:   sev,
		Req:        req,
	})
}

func makeFinding(opt findingOpts) (model.Finding, bool) {
	rel, ok := relativizePath(opt.Path, opt.Req.RepoRoot)
	if !ok {
		return model.Finding{}, false
	}
	native := strings.TrimSpace(opt.NativeRule)
	if native == "" {
		native = slugRuleID(opt.Message)
	}
	ruleID := opt.Tool + "." + native
	titleSrc := opt.Title
	if titleSrc == "" {
		titleSrc = opt.Message
	}
	desc := opt.Message
	line := opt.Line
	if line <= 0 {
		line = 1
		desc += noLineNote
	}
	return model.Finding{
		RuleID:      ruleID,
		Category:    categoryAnalyzer,
		Title:       truncateTitle(titleSrc),
		Description: desc,
		Severity:    opt.Severity,
		Confidence:  1.0,
		Origin:      model.OriginAnalyzer,
		Tool:        opt.Tool,
		Path:        rel,
		Line:        line,
		EndLine:     opt.EndLine,
		Suggestion:  opt.Suggestion,
		CWE:         opt.CWE,
		Fingerprint: model.ComputeFingerprint(ruleID, rel, opt.Message),
	}, true
}

func skipLine(format, line string) {
	slog.Default().Debug("skipping unparseable analyzer line", "format", format, "line", line)
}

func looksIndented(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

func appendFinding(dst []model.Finding, f model.Finding, ok bool) []model.Finding {
	if !ok {
		return dst
	}
	return append(dst, f)
}

func wrapFormat(format string, err error) error {
	return fmt.Errorf("%s: %w", format, err)
}
