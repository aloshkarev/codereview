package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

// minSnippetRunes is the shortest quote that counts as grounding.
// Below this, a character taken from the cited line would pass. Six
// matches the critic's evidence-bearing floor so a keep cannot rest
// on a shorter quote than a usable refute. A complete call opening
// (identifier of minCallIdentRunes plus "(") is the only exception.
const minSnippetRunes = 6

// minCallIdentRunes is the shortest callee name that may ground
// below minSnippetRunes. Four letters covers eval/exec/open/gets
// and rejects i(/fn(/abs(.
const minCallIdentRunes = 4

// criticReasonRuneCap bounds stored critic text so a refute is
// debuggable without dumping hunks or secrets.
const criticReasonRuneCap = 80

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
	ReasonCallerSiteNotInIndex              = "caller_site_not_in_index"
	ReasonLayerEdgeNotFound                 = "layer_edge_not_found"
	ReasonUnfalsifiableClaim                = "unfalsifiable_claim"
	ReasonIndexUnavailable                  = "index_unavailable"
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

func allowsOutOfChangeSet(f model.Finding, cs *model.ChangeSet, req rules.EvidenceReq) bool {
	if req.PrimaryOnChangedLine {
		return false
	}
	if f.Category != string(rules.ClassArchitecture) {
		return false
	}
	if cs == nil {
		return false
	}
	for _, sp := range f.Evidence {
		if _, ok := cs.FileByNewPath(sp.Path); ok {
			return true
		}
	}
	return false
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
		if !allowsOutOfChangeSet(f, cs, req) {
			add(ReasonPathNotInChangeSet)
		}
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

	spanMatched := make([]bool, len(f.Evidence))
	if files == nil {
		add(ReasonPathNotFound)
		return GroundingResult{Reasons: dropKeepNotes(reasons)}
	}

	for i, sp := range f.Evidence {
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
		matched := spanMatches(sp.Snippet, cited, req.AllowRedactedSnippet)
		if req.SpanMustMatchFile && !matched {
			add(ReasonSpanMismatch)
			continue
		}
		spanMatched[i] = matched
	}

	// Shape B is a single span that actually matches the cited line
	// (verbatim or with "***" standing in for a non-empty secret). The
	// marker is not the discriminator: a wildcard-only snippet does not
	// match, and a TLS flag without stars does.
	shapeB := req.AllowRedactedSnippet && len(f.Evidence) == 1 && spanMatched[0]
	effectiveMin := req.MinSpans
	if req.RequireSpan && effectiveMin < 1 {
		effectiveMin = 1
	}
	if shapeB {
		effectiveMin = 1
	}

	if req.RequireSpan && len(f.Evidence) == 0 {
		add(ReasonNoEvidence)
	}
	if len(f.Evidence) < effectiveMin {
		add(ReasonTooFewSpans)
	}
	if req.RequireSourceAndSink && !shapeB && len(f.Evidence) >= 2 && sameSpan(f.Evidence[0], f.Evidence[1]) {
		add(ReasonMissingSourceOrSink)
	}
	if req.RequireCallerSite && !shapeB && len(f.Evidence) >= 2 && sameSpan(f.Evidence[0], f.Evidence[1]) {
		add(ReasonMissingCallerSite)
	}

	fatal := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if r == ReasonOutOfDiff {
			continue
		}
		fatal = append(fatal, r)
	}
	if len(fatal) > 0 {
		return GroundingResult{Grounded: false, Reasons: fatal}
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
	sn := prepareSnippet(snippet)
	ci := prepareSnippet(cited)
	snN := model.NormalizeCode(sn)
	ciN := model.NormalizeCode(ci)
	if snippetLongEnough(snN) && tokenBoundedContains(ciN, snN) {
		return true
	}
	snC := compactCode(snN)
	ciC := compactCode(ciN)
	if snippetLongEnough(snC) && tokenBoundedContains(ciC, snC) {
		return true
	}
	if allowRedacted && strings.Contains(snN, "***") {
		return matchRedacted(snN, ciN) || matchRedacted(snC, ciC)
	}
	return false
}

// prepareSnippet strips model-echo artefacts: numbered hunk prefixes,
// a single leading unified-diff marker, typographic quotes, and a
// trailing semicolon outside strings. It does not delete file comments.
func prepareSnippet(s string) string {
	s = stripNumberedPrefixes(s)
	s = stripDiffMarkers(s)
	s = stripSmartQuotes(s)
	s = stripTrailingSemicolons(s)
	return s
}

func stripNumberedPrefixes(s string) string {
	parts := strings.Split(s, "\n")
	for i, line := range parts {
		parts[i] = stripNumberedPrefix(line)
	}
	return strings.Join(parts, "\n")
}

func stripDiffMarkers(s string) string {
	parts := strings.Split(s, "\n")
	for i, line := range parts {
		if line == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		if r != '+' && r != '-' {
			continue
		}
		rest := line[size:]
		if strings.HasPrefix(rest, " ") {
			rest = rest[1:]
		}
		parts[i] = rest
	}
	return strings.Join(parts, "\n")
}

func stripSmartQuotes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\u201c', '\u201d', '\u2018', '\u2019':
			// Models wrap code in typographic quotes; those marks are
			// not part of the cited line. Deleting them (rather than
			// mapping to ASCII) is what lets xs[i] = “0” match xs[i] = 0.
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func stripTrailingSemicolons(s string) string {
	parts := strings.Split(s, "\n")
	for i, line := range parts {
		parts[i] = stripTrailingSemicolonOutsideStrings(line)
	}
	return strings.Join(parts, "\n")
}

func stripTrailingSemicolonOutsideStrings(line string) string {
	if line == "" {
		return line
	}
	cut := -1
	inDouble, inSingle := false, false
	escape := false
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		if inDouble || inSingle {
			if escape {
				escape = false
				i += size
				continue
			}
			if r == '\\' {
				escape = true
				i += size
				continue
			}
			if inDouble && r == '"' {
				inDouble = false
			} else if inSingle && r == '\'' {
				inSingle = false
			}
			i += size
			continue
		}
		switch r {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case ';':
			cut = i
		default:
			if !unicode.IsSpace(r) {
				cut = -1
			}
		}
		i += size
	}
	if cut < 0 || inDouble || inSingle {
		return line
	}
	return line[:cut] + line[cut+1:]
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
	if len(parts) < 2 {
		return false
	}
	nonEmpty := 0
	for _, p := range parts {
		if p != "" {
			nonEmpty++
		}
	}
	if nonEmpty == 0 {
		return false
	}
	rest := cited
	for i, p := range parts {
		if p == "" {
			if i == len(parts)-1 {
				return rest != ""
			}
			continue
		}
		idx := strings.Index(rest, p)
		if idx < 0 {
			return false
		}
		if i > 0 && idx == 0 {
			return false
		}
		rest = rest[idx+len(p):]
	}
	return true
}

func redactedGaps(snippet, cited string) []string {
	parts := strings.Split(snippet, "***")
	if len(parts) < 2 {
		return nil
	}
	var gaps []string
	rest := cited
	for i, p := range parts {
		if p == "" {
			if i == len(parts)-1 && rest != "" {
				gaps = append(gaps, rest)
			}
			continue
		}
		idx := strings.Index(rest, p)
		if idx < 0 {
			return nil
		}
		if i > 0 && idx > 0 {
			gaps = append(gaps, rest[:idx])
		}
		rest = rest[idx+len(p):]
	}
	return gaps
}

func tokenBoundedContains(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	start := 0
	for start <= len(haystack) {
		i := strings.Index(haystack[start:], needle)
		if i < 0 {
			return false
		}
		i += start
		if tokenBoundaryAt(haystack, i, i+len(needle)) {
			return true
		}
		start = i + 1
	}
	return false
}

func tokenBoundaryAt(s string, start, end int) bool {
	if start < 0 || end > len(s) || start > end {
		return false
	}
	if start > 0 {
		left, _ := utf8.DecodeLastRuneInString(s[:start])
		first, _ := utf8.DecodeRuneInString(s[start:])
		if isIdentRune(left) && isIdentRune(first) {
			return false
		}
	}
	if end < len(s) {
		last, _ := utf8.DecodeLastRuneInString(s[:end])
		right, _ := utf8.DecodeRuneInString(s[end:])
		if isIdentRune(last) && isIdentRune(right) {
			return false
		}
	}
	return true
}

func snippetLongEnough(s string) bool {
	n := utf8.RuneCountInString(s)
	if n >= minSnippetRunes {
		return true
	}
	return isCallOpening(s)
}

// isCallOpening reports a complete callee plus "(" and nothing else.
// It is the only below-floor quote that is not a fragment: eval(, exec(,
// open(, gets(. A lone identifier, i(, or a suffix of a longer name
// does not qualify (token-boundary is applied by the caller).
func isCallOpening(s string) bool {
	if !strings.HasSuffix(s, "(") {
		return false
	}
	ident := s[:len(s)-len("(")]
	rs := []rune(ident)
	if len(rs) < minCallIdentRunes {
		return false
	}
	if !unicode.IsLetter(rs[0]) && rs[0] != '_' {
		return false
	}
	for _, r := range rs[1:] {
		if !isIdentRune(r) {
			return false
		}
	}
	return true
}

func isIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func hasReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}
