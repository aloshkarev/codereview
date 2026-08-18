package analyzers

import (
	"slices"

	"gitlab.local/tools/codereview/internal/model"
)

type ScopeMode int

const (
	ScopeChangedLines ScopeMode = iota
	ScopeChangedFiles
	ScopeAll
)

// RestrictToChangedLines filters analyzer findings to the merge-request diff.
// ScopeChangedLines keeps a finding only when Path is a changed file and Line
// is an added line. ScopeChangedFiles keeps any line in a changed file.
// ScopeAll returns findings unchanged.
func RestrictToChangedLines(findings []model.Finding, cs *model.ChangeSet, mode ScopeMode) []model.Finding {
	if mode == ScopeAll {
		return findings
	}
	if cs == nil {
		return nil
	}
	out := make([]model.Finding, 0, len(findings))
	for _, f := range findings {
		fc, ok := cs.FileByNewPath(f.Path)
		if !ok {
			continue
		}
		switch mode {
		case ScopeChangedFiles:
			out = append(out, f)
		case ScopeChangedLines:
			if slices.Contains(fc.AddedNewLines(), f.Line) {
				out = append(out, f)
			}
		}
	}
	return out
}
