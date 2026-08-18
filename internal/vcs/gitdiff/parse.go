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
				cur.OldPath = strings.TrimPrefix(line, "rename from ")
			}
			i++
		case strings.HasPrefix(line, "rename to "):
			if cur != nil {
				cur.Kind = model.ChangeRenamed
				cur.NewPath = strings.TrimPrefix(line, "rename to ")
			}
			i++
		case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
			if cur != nil {
				cur.Binary = true
			}
			i++
		case strings.HasPrefix(line, "--- "):
			if cur != nil {
				if p := fileHeaderPath(line[len("--- "):]); p != "" {
					cur.OldPath = p
				}
			}
			i++
		case strings.HasPrefix(line, "+++ "):
			if cur != nil {
				if p := fileHeaderPath(line[len("+++ "):]); p != "" {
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
	const sep = " b/"
	i := strings.Index(rest, sep)
	if !strings.HasPrefix(rest, "a/") || i < 0 {
		return "", "", fmt.Errorf("malformed diff --git line: %s", line)
	}
	return rest[len("a/"):i], rest[i+len(sep):], nil
}

func fileHeaderPath(s string) string {
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		return s[2:]
	}
	return s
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
