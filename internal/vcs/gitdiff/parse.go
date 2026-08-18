package gitdiff

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"gitlab.local/tools/codereview/internal/model"
)

// ParseUnified parses a git-style unified diff into per-file changes.
func ParseUnified(r io.Reader) ([]model.FileChange, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read diff: %w", err)
	}
	return parseUnified(string(data))
}

// ParseHunks parses a hunk-only diff body, as returned per file by the GitLab
// merge request changes API, where the diff --git and ---/+++ headers are absent.
func ParseHunks(diff string) ([]model.Hunk, error) {
	lines := splitLines(diff)
	var hunks []model.Hunk
	for i := 0; i < len(lines); {
		if strings.HasPrefix(lines[i], "@@") {
			h, next, err := parseOneHunk(lines, i)
			if err != nil {
				return nil, err
			}
			hunks = append(hunks, h)
			i = next
			continue
		}
		i++
	}
	return hunks, nil
}

func parseUnified(diff string) ([]model.FileChange, error) {
	lines := splitLines(diff)
	var files []model.FileChange
	var cur *model.FileChange

	flush := func() {
		if cur == nil {
			return
		}
		cur.Language = detectFileLanguage(*cur)
		files = append(files, *cur)
		cur = nil
	}

	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			oldPath, newPath, err := parseGitPaths(line)
			if err != nil {
				return nil, err
			}
			cur = &model.FileChange{
				OldPath: oldPath,
				NewPath: newPath,
				Kind:    model.ChangeModified,
			}
			i++
		case strings.HasPrefix(line, "new file mode "):
			if cur != nil {
				cur.Kind = model.ChangeAdded
			}
			i++
		case strings.HasPrefix(line, "deleted file mode "):
			if cur != nil {
				cur.Kind = model.ChangeDeleted
			}
			i++
		case strings.HasPrefix(line, "rename from "):
			if cur != nil {
				cur.Kind = model.ChangeRenamed
				p, err := unquotePath(strings.TrimPrefix(line, "rename from "))
				if err != nil {
					return nil, fmt.Errorf("unquote rename from path: %w", err)
				}
				cur.OldPath = p
			}
			i++
		case strings.HasPrefix(line, "rename to "):
			if cur != nil {
				cur.Kind = model.ChangeRenamed
				p, err := unquotePath(strings.TrimPrefix(line, "rename to "))
				if err != nil {
					return nil, fmt.Errorf("unquote rename to path: %w", err)
				}
				cur.NewPath = p
			}
			i++
		case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
			if cur != nil {
				cur.Binary = true
			}
			i++
		case strings.HasPrefix(line, "--- "):
			if cur != nil {
				p, err := fileHeaderPath(line[len("--- "):])
				if err != nil {
					return nil, err
				}
				if p != "" {
					cur.OldPath = p
				}
			}
			i++
		case strings.HasPrefix(line, "+++ "):
			if cur != nil {
				p, err := fileHeaderPath(line[len("+++ "):])
				if err != nil {
					return nil, err
				}
				if p != "" {
					cur.NewPath = p
				}
			}
			i++
		case strings.HasPrefix(line, "@@"):
			if cur == nil {
				cur = &model.FileChange{Kind: model.ChangeModified}
			}
			h, next, err := parseOneHunk(lines, i)
			if err != nil {
				return nil, err
			}
			cur.Hunks = append(cur.Hunks, h)
			i = next
		default:
			i++
		}
	}
	flush()
	return files, nil
}

func detectFileLanguage(fc model.FileChange) model.Language {
	path := fc.NewPath
	if fc.Kind == model.ChangeDeleted || path == "" {
		path = fc.OldPath
	}
	return model.DetectLanguage(path)
}

func parseGitPaths(line string) (oldPath, newPath string, err error) {
	rest := strings.TrimPrefix(line, "diff --git ")
	oldPath, newPath, ok, err := parseGitPathTokens(rest)
	if err != nil {
		return "", "", fmt.Errorf("malformed diff --git line: %s: %w", line, err)
	}
	if ok {
		return oldPath, newPath, nil
	}
	// Unquoted paths may contain spaces; git separates them with " b/".
	const sep = " b/"
	i := strings.Index(rest, sep)
	if !strings.HasPrefix(rest, "a/") || i < 0 {
		return "", "", fmt.Errorf("malformed diff --git line: %s", line)
	}
	return rest[len("a/"):i], rest[i+len(sep):], nil
}

func parseGitPathTokens(rest string) (oldPath, newPath string, ok bool, err error) {
	oldQuoted := quotedToken(strings.TrimLeft(rest, " "))
	oldTok, rest, err := nextPathToken(rest)
	if err != nil {
		if oldQuoted {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	newQuoted := quotedToken(strings.TrimLeft(rest, " "))
	newTok, rest, err := nextPathToken(rest)
	if err != nil {
		if oldQuoted || newQuoted {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	oldPath, err = gitPathFromToken(oldTok, "a/")
	if err != nil {
		if quotedToken(oldTok) {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	newPath, err = gitPathFromToken(newTok, "b/")
	if err != nil {
		if quotedToken(oldTok) || quotedToken(newTok) {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	// Token scan is unambiguous only when the header is fully consumed.
	// Unquoted paths with spaces cannot be uniquely tokenized; git quotes
	// them (core.quotePath). A leftover after an unquoted token falls back
	// to the " b/" split, the only heuristic that can recover such a path.
	leftover := strings.TrimSpace(rest)
	if leftover != "" {
		if oldQuoted && newQuoted {
			return "", "", false, fmt.Errorf("leftover %q after git path tokens", leftover)
		}
		return "", "", false, nil
	}
	return oldPath, newPath, true, nil
}

func quotedToken(tok string) bool {
	return strings.HasPrefix(tok, `"`)
}

func nextPathToken(s string) (token, rest string, err error) {
	s = strings.TrimLeft(s, " ")
	if s == "" {
		return "", "", fmt.Errorf("missing path token")
	}
	if s[0] != '"' {
		i := strings.IndexByte(s, ' ')
		if i < 0 {
			return s, "", nil
		}
		return s[:i], s[i:], nil
	}
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			return s[:i+1], s[i+1:], nil
		}
	}
	return "", "", fmt.Errorf("unterminated quoted path %s", s)
}

func gitPathFromToken(tok, prefix string) (string, error) {
	p, err := unquotePath(tok)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(p, prefix) {
		return "", fmt.Errorf("git path %q is missing %s prefix", p, prefix)
	}
	return p[len(prefix):], nil
}

func fileHeaderPath(s string) (string, error) {
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	s, err := unquotePath(s)
	if err != nil {
		return "", fmt.Errorf("unquote file header path: %w", err)
	}
	if s == "/dev/null" {
		return "", nil
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		return s[2:], nil
	}
	return s, nil
}

// unquotePath decodes a git C-style quoted path.
// strconv.Unquote is not usable here: it follows Go string-literal rules,
// which reject git's three-digit octal escapes for bytes above 0x7F and
// interpret \NNN as a rune rather than a raw byte. Git emits a UTF-8
// filename as a sequence of \NNN octal bytes; those must be collected
// into a byte slice and only then turned into a string.
func unquotePath(s string) (string, error) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s, nil
	}
	inner := s[1 : len(s)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			out = append(out, inner[i])
			continue
		}
		if i+1 >= len(inner) {
			return "", fmt.Errorf("malformed escape in quoted path %s: truncated escape \\", s)
		}
		i++
		switch inner[i] {
		case '\\':
			out = append(out, '\\')
		case '"':
			out = append(out, '"')
		case 't':
			out = append(out, '\t')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 'f':
			out = append(out, '\f')
		case 'v':
			out = append(out, '\v')
		case 'b':
			out = append(out, '\b')
		case 'a':
			out = append(out, '\a')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			if i+2 >= len(inner) {
				return "", fmt.Errorf("malformed escape in quoted path %s: truncated octal escape \\%s", s, inner[i:])
			}
			d1, d2, d3 := inner[i], inner[i+1], inner[i+2]
			if d2 < '0' || d2 > '7' || d3 < '0' || d3 > '7' {
				return "", fmt.Errorf("malformed escape in quoted path %s: malformed octal escape \\%c%c%c", s, d1, d2, d3)
			}
			out = append(out, (d1-'0')<<6|(d2-'0')<<3|(d3-'0'))
			i += 2
		default:
			return "", fmt.Errorf("malformed escape in quoted path %s: unknown escape \\%c", s, inner[i])
		}
	}
	return string(out), nil
}

func parseOneHunk(lines []string, i int) (model.Hunk, int, error) {
	h, err := parseHunkHeader(lines[i])
	if err != nil {
		return model.Hunk{}, i, err
	}
	i++
	oldNum, newNum := h.OldStart, h.NewStart
	oldSeen, newSeen := 0, 0
	for i < len(lines) && (oldSeen < h.OldCount || newSeen < h.NewCount) {
		line := lines[i]
		if strings.HasPrefix(line, "\\") {
			i++
			continue
		}
		if line == "" || strings.HasPrefix(line, " ") {
			text := ""
			if len(line) > 0 {
				text = line[1:]
			}
			h.Lines = append(h.Lines, model.Line{
				Kind:    model.LineContext,
				OldLine: oldNum,
				NewLine: newNum,
				Text:    text,
			})
			oldNum++
			newNum++
			oldSeen++
			newSeen++
			i++
			continue
		}
		if strings.HasPrefix(line, "+") {
			h.Lines = append(h.Lines, model.Line{
				Kind:    model.LineAdded,
				OldLine: 0,
				NewLine: newNum,
				Text:    line[1:],
			})
			newNum++
			newSeen++
			i++
			continue
		}
		if strings.HasPrefix(line, "-") {
			h.Lines = append(h.Lines, model.Line{
				Kind:    model.LineRemoved,
				OldLine: oldNum,
				NewLine: 0,
				Text:    line[1:],
			})
			oldNum++
			oldSeen++
			i++
			continue
		}
		break
	}
	for i < len(lines) && strings.HasPrefix(lines[i], "\\") {
		i++
	}
	return h, i, nil
}

func parseHunkHeader(line string) (model.Hunk, error) {
	const prefix = "@@ -"
	if !strings.HasPrefix(line, prefix) {
		return model.Hunk{}, fmt.Errorf("malformed hunk header: %s", line)
	}
	rest := line[len(prefix):]
	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		return model.Hunk{}, fmt.Errorf("malformed hunk header: %s", line)
	}
	oldSpec, rest := rest[:sp], rest[sp+1:]
	if !strings.HasPrefix(rest, "+") {
		return model.Hunk{}, fmt.Errorf("malformed hunk header: %s", line)
	}
	rest = rest[1:]
	end := strings.Index(rest, " @@")
	var newSpec string
	if end < 0 {
		if rest == "" || strings.Contains(rest, " ") {
			return model.Hunk{}, fmt.Errorf("malformed hunk header: %s", line)
		}
		newSpec = rest
	} else {
		newSpec = rest[:end]
	}
	oldStart, oldCount, err := parseHunkRange(oldSpec)
	if err != nil {
		return model.Hunk{}, fmt.Errorf("malformed hunk header: %s: %w", line, err)
	}
	newStart, newCount, err := parseHunkRange(newSpec)
	if err != nil {
		return model.Hunk{}, fmt.Errorf("malformed hunk header: %s: %w", line, err)
	}
	return model.Hunk{
		Header:   line,
		OldStart: oldStart,
		OldCount: oldCount,
		NewStart: newStart,
		NewCount: newCount,
	}, nil
}

func parseHunkRange(spec string) (start, count int, err error) {
	startStr, countStr, ok := strings.Cut(spec, ",")
	start, err = strconv.Atoi(startStr)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return start, 1, nil
	}
	count, err = strconv.Atoi(countStr)
	if err != nil {
		return 0, 0, err
	}
	return start, count, nil
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}
