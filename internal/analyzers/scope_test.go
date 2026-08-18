package analyzers

import (
	"slices"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func scopeChangeSet() *model.ChangeSet {
	return &model.ChangeSet{
		Files: []model.FileChange{
			{
				OldPath:  "pkg/app.go",
				NewPath:  "pkg/app.go",
				Kind:     model.ChangeModified,
				Language: model.LangGo,
				Hunks: []model.Hunk{
					{
						Header:   "@@ -1,3 +1,4 @@",
						OldStart: 1,
						OldCount: 3,
						NewStart: 1,
						NewCount: 4,
						Lines: []model.Line{
							{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "package app"},
							{Kind: model.LineAdded, OldLine: 0, NewLine: 2, Text: `import "fmt"`},
							{Kind: model.LineContext, OldLine: 2, NewLine: 3, Text: ""},
							{Kind: model.LineContext, OldLine: 3, NewLine: 4, Text: "func main() {"},
						},
					},
				},
			},
		},
	}
}

func scopeFindings() []model.Finding {
	return []model.Finding{
		{RuleID: "on-added", Path: "pkg/app.go", Line: 2},
		{RuleID: "on-context", Path: "pkg/app.go", Line: 4},
		{RuleID: "on-other-file", Path: "pkg/skip.go", Line: 1},
		{RuleID: "on-unchanged-line", Path: "pkg/app.go", Line: 99},
	}
}

func ids(findings []model.Finding) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = f.RuleID
	}
	return out
}

func TestRestrictToChangedLinesKeepsAddedLinesOnly(t *testing.T) {
	got := RestrictToChangedLines(scopeFindings(), scopeChangeSet(), ScopeChangedLines)
	want := []string{"on-added"}
	if !slices.Equal(ids(got), want) {
		t.Errorf("ScopeChangedLines = %v, want %v", ids(got), want)
	}
}

func TestRestrictToChangedFilesKeepsAnyLineInChangedFile(t *testing.T) {
	got := RestrictToChangedLines(scopeFindings(), scopeChangeSet(), ScopeChangedFiles)
	want := []string{"on-added", "on-context", "on-unchanged-line"}
	if !slices.Equal(ids(got), want) {
		t.Errorf("ScopeChangedFiles = %v, want %v", ids(got), want)
	}
}

func TestRestrictToChangedLinesScopeAllKeepsEverything(t *testing.T) {
	in := scopeFindings()
	got := RestrictToChangedLines(in, scopeChangeSet(), ScopeAll)
	if !slices.Equal(ids(got), ids(in)) {
		t.Errorf("ScopeAll = %v, want %v", ids(got), ids(in))
	}
}
