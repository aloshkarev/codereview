package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

// Machine-readable rejection tokens. Operators grep these; do not reword.
const (
	ReasonNoEvidence                        = "no_evidence"
	ReasonTooFewSpans                       = "too_few_spans"
	ReasonPathNotInChangeSet                = "path_not_in_changeset"
	ReasonPathNotFound                      = "path_not_found"
	ReasonPathEscapesRoot                   = "path_escapes_root"
	ReasonLineOutOfRange                    = "line_out_of_range"
	ReasonInvalidSpanRange                  = "invalid_span_range"
	ReasonSpanMismatch                      = "span_mismatch"
	ReasonPrimaryNotOnChangedLine           = "primary_not_on_changed_line"
	ReasonOutOfDiff                         = "out-of-diff"
	ReasonMissingSourceOrSink               = "missing_source_or_sink"
	ReasonMissingCallerSite                 = "missing_caller_site"
	ReasonMissingHotPathReason              = "missing_hot_path_reason"
	ReasonCriticRefuted                     = "critic_refuted"
	ReasonCriticUnusable                    = "critic_unusable"
	ReasonCriticUnavailable                 = "critic_unavailable"
	ReasonDedupFingerprint                  = "dedup_fingerprint"
	ReasonDedupProximity                    = "dedup_proximity"
	ReasonDedupLLM                          = "dedup_llm"
	ReasonConfidenceBelowFloor              = "confidence_below_floor"
	ReasonConfidenceBelowFloorUnconstrained = "confidence_below_floor_unconstrained"
)

type GroundingResult struct {
	Grounded bool
	Reasons  []string
}

type FileReader interface {
	ReadFile(path string) ([]byte, error)
}

type OSFileReader struct{ Root string }

func (r OSFileReader) ReadFile(path string) ([]byte, error) {
	if strings.TrimSpace(r.Root) == "" {
		return nil, fmt.Errorf("pipeline: empty file root")
	}
	if err := rejectEscapingPath(path); err != nil {
		return nil, err
	}
	root := filepath.Clean(r.Root)
	joined := filepath.Join(root, filepath.FromSlash(path))
	rel, err := filepath.Rel(root, joined)
	if err != nil {
		return nil, fmt.Errorf("pipeline: path %s: %w", path, err)
	}
	if !inRoot(rel) {
		return nil, fmt.Errorf("pipeline: path escapes root: %s", path)
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return nil, fmt.Errorf("pipeline: read %s: %w", path, err)
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootResolved = root
	}
	rel2, err := filepath.Rel(rootResolved, resolved)
	if err != nil || !inRoot(rel2) {
		return nil, fmt.Errorf("pipeline: path escapes root: %s", path)
	}
	b, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("pipeline: read %s: %w", path, err)
	}
	return b, nil
}

func inRoot(rel string) bool {
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func rejectEscapingPath(path string) error {
	if path == "" {
		return fmt.Errorf("pipeline: empty path")
	}
	if filepath.IsAbs(path) || filepath.IsAbs(filepath.FromSlash(path)) {
		return fmt.Errorf("pipeline: path escapes root: %s", path)
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("pipeline: path escapes root: %s", path)
	}
	if strings.Contains(path, "\x00") {
		return fmt.Errorf("pipeline: path escapes root: %s", path)
	}
	return nil
}

type cachedReader struct {
	inner FileReader
	mu    sync.Mutex
	cache map[string]cachedFile
}

type cachedFile struct {
	data []byte
	err  error
}

func newCachedReader(inner FileReader) *cachedReader {
	return &cachedReader{inner: inner, cache: make(map[string]cachedFile)}
}

func (c *cachedReader) ReadFile(path string) ([]byte, error) {
	if c == nil || c.inner == nil {
		return nil, fmt.Errorf("pipeline: nil file reader")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ent, ok := c.cache[path]; ok {
		return ent.data, ent.err
	}
	data, err := c.inner.ReadFile(path)
	c.cache[path] = cachedFile{data: data, err: err}
	return data, err
}

// CheckGrounding is deterministic. It never consults a model.
func CheckGrounding(f model.Finding, files FileReader, cs *model.ChangeSet, req rules.EvidenceReq) GroundingResult {
	var reasons []string
	add := func(r string) {
		for _, have := range reasons {
			if have == r {
				return
			}
		}
		reasons = append(reasons, r)
	}

	if cs == nil || f.Path == "" {
		add(ReasonPathNotInChangeSet)
		return GroundingResult{Reasons: reasons}
	}
	if err := rejectEscapingPath(f.Path); err != nil {
		add(ReasonPathEscapesRoot)
		return GroundingResult{Reasons: reasons}
	}
	fc, inChange := cs.FileByNewPath(f.Path)
	if !inChange {
		add(ReasonPathNotInChangeSet)
	}

	secret := isSecretShape(req, f)
	effectiveMin := req.MinSpans
	if req.RequireSpan && effectiveMin < 1 {
		effectiveMin = 1
	}
	if secret {
		effectiveMin = 1
	}

	if req.RequireSpan && len(f.Evidence) == 0 {
		add(ReasonNoEvidence)
	}
	if len(f.Evidence) < effectiveMin {
		add(ReasonTooFewSpans)
	}
	if req.RequireHotPathReason && strings.TrimSpace(f.Description) == "" {
		add(ReasonMissingHotPathReason)
	}

	if req.PrimaryOnChangedLine && inChange {
		if !isAddedLine(fc, f.Line) {
			add(ReasonPrimaryNotOnChangedLine)
		}
	} else if inChange && !isAddedLine(fc, f.Line) {
		add(ReasonOutOfDiff)
	}

	if req.RequireSourceAndSink && !secret && len(f.Evidence) >= 2 && sameSpan(f.Evidence[0], f.Evidence[1]) {
		add(ReasonMissingSourceOrSink)
	}
	if req.RequireCallerSite && !secret && len(f.Evidence) >= 2 && sameSpan(f.Evidence[0], f.Evidence[1]) {
		add(ReasonMissingCallerSite)
	}

	if files == nil {
		add(ReasonPathNotFound)
		return GroundingResult{Reasons: dropKeepNotes(reasons)}
	}

	for _, sp := range f.Evidence {
		if err := rejectEscapingPath(sp.Path); err != nil {
			add(ReasonPathEscapesRoot)
			continue
		}
		if sp.StartLine < 1 || sp.EndLine < sp.StartLine {
			add(ReasonInvalidSpanRange)
			continue
		}
		body, err := files.ReadFile(sp.Path)
		if err != nil {
			if strings.Contains(err.Error(), "escapes root") {
				add(ReasonPathEscapesRoot)
			} else {
				add(ReasonPathNotFound)
			}
			continue
		}
		lines := splitFileLines(body)
		if sp.EndLine > len(lines) {
			add(ReasonLineOutOfRange)
			continue
		}
		cited := strings.Join(lines[sp.StartLine-1:sp.EndLine], "\n")
		if req.SpanMustMatchFile && !spanMatches(sp.Snippet, cited, secret || (req.AllowRedactedSnippet && strings.Contains(sp.Snippet, "***"))) {
			add(ReasonSpanMismatch)
		}
	}

	keepNotes := map[string]bool{ReasonOutOfDiff: true}
	fatal := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if keepNotes[r] {
			continue
		}
		fatal = append(fatal, r)
	}
	if len(fatal) > 0 {
		return GroundingResult{Grounded: false, Reasons: reasons}
	}
	return GroundingResult{Grounded: true, Reasons: reasons}
}

func dropKeepNotes(reasons []string) []string {
	out := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if r == ReasonOutOfDiff {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return reasons
	}
	return out
}

func isSecretShape(req rules.EvidenceReq, f model.Finding) bool {
	if !req.AllowRedactedSnippet || len(f.Evidence) != 1 {
		return false
	}
	return strings.Contains(f.Evidence[0].Snippet, "***")
}

func isAddedLine(fc *model.FileChange, line int) bool {
	if fc == nil || line < 1 {
		return false
	}
	for _, n := range fc.AddedNewLines() {
		if n == line {
			return true
		}
	}
	return false
}

func sameSpan(a, b model.EvidenceSpan) bool {
	return a.Path == b.Path && a.StartLine == b.StartLine && a.EndLine == b.EndLine
}

func splitFileLines(body []byte) []string {
	s := string(body)
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func spanMatches(snippet, cited string, allowRedacted bool) bool {
	sn := stripNumberedPrefixes(snippet)
	ci := stripNumberedPrefixes(cited)
	snN := model.NormalizeCode(sn)
	ciN := model.NormalizeCode(ci)
	if snN == "" {
		return false
	}
	if strings.Contains(ciN, snN) {
		return true
	}
	snC := compactCode(snN)
	ciC := compactCode(ciN)
	if snC != "" && strings.Contains(ciC, snC) {
		return true
	}
	if allowRedacted && strings.Contains(snN, "***") {
		return matchRedacted(snN, ciN) || matchRedacted(snC, ciC)
	}
	return false
}

func stripNumberedPrefixes(s string) string {
	parts := strings.Split(s, "\n")
	for i, line := range parts {
		parts[i] = stripNumberedPrefix(line)
	}
	return strings.Join(parts, "\n")
}

func stripNumberedPrefix(line string) string {
	if len(line) >= 6 && line[4] == '|' && line[5] == ' ' {
		ok := true
		for i := 0; i < 4; i++ {
			if line[i] < '0' || line[i] > '9' {
				ok = false
				break
			}
		}
		if ok {
			return line[6:]
		}
	}
	return line
}

func compactCode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inDouble, inSingle := false, false
	escape := false
	for _, r := range s {
		if inDouble || inSingle {
			b.WriteRune(r)
			if escape {
				escape = false
				continue
			}
			if r == '\\' {
				escape = true
				continue
			}
			if inDouble && r == '"' {
				inDouble = false
			} else if inSingle && r == '\'' {
				inSingle = false
			}
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		}
		b.WriteRune(r)
	}
	return b.String()
}

func matchRedacted(snippet, cited string) bool {
	parts := strings.Split(snippet, "***")
	rest := cited
	for _, p := range parts {
		if p == "" {
			continue
		}
		i := strings.Index(rest, p)
		if i < 0 {
			return false
		}
		rest = rest[i+len(p):]
	}
	return true
}

func hasReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}
