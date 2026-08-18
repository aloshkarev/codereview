package model

import (
	"slices"
	"testing"
)

// twoHunkFile is a modified Go file with an added import in the first hunk
// and a removed call in the second.
func twoHunkFile() FileChange {
	return FileChange{
		OldPath:  "pkg/app.go",
		NewPath:  "pkg/app.go",
		Kind:     ChangeModified,
		Language: LangGo,
		Hunks: []Hunk{
			{
				Header:   "@@ -1,3 +1,4 @@",
				OldStart: 1,
				OldCount: 3,
				NewStart: 1,
				NewCount: 4,
				Lines: []Line{
					{Kind: LineContext, OldLine: 1, NewLine: 1, Text: "package app"},
					{Kind: LineAdded, OldLine: 0, NewLine: 2, Text: `import "fmt"`},
					{Kind: LineContext, OldLine: 2, NewLine: 3, Text: ""},
					{Kind: LineContext, OldLine: 3, NewLine: 4, Text: "func main() {"},
				},
			},
			{
				Header:   "@@ -20,3 +21,2 @@",
				OldStart: 20,
				OldCount: 3,
				NewStart: 21,
				NewCount: 2,
				Lines: []Line{
					{Kind: LineContext, OldLine: 20, NewLine: 21, Text: "\tfoo()"},
					{Kind: LineRemoved, OldLine: 21, NewLine: 0, Text: "\tbar()"},
					{Kind: LineContext, OldLine: 22, NewLine: 22, Text: "}"},
				},
			},
		},
	}
}

func TestFileChangeAddedAndRemovedLines(t *testing.T) {
	fc := twoHunkFile()
	if got := fc.AddedNewLines(); !slices.Equal(got, []int{2}) {
		t.Errorf("AddedNewLines = %v, want [2]", got)
	}
	if got := fc.RemovedOldLines(); !slices.Equal(got, []int{21}) {
		t.Errorf("RemovedOldLines = %v, want [21]", got)
	}
}

func TestFileChangeHasNewLine(t *testing.T) {
	fc := twoHunkFile()
	for _, n := range []int{1, 2, 3, 4, 21, 22} {
		if !fc.HasNewLine(n) {
			t.Errorf("HasNewLine(%d) = false, want true", n)
		}
	}
	for _, n := range []int{0, 5, 20, 99} {
		if fc.HasNewLine(n) {
			t.Errorf("HasNewLine(%d) = true, want false", n)
		}
	}
}

func TestFileChangeHunkForNewLine(t *testing.T) {
	fc := twoHunkFile()

	h, ok := fc.HunkForNewLine(2)
	if !ok {
		t.Fatal("HunkForNewLine(2): not found")
	}
	if h.Header != fc.Hunks[0].Header || h.NewStart != 1 {
		t.Errorf("HunkForNewLine(2) returned hunk %q start %d, want first hunk", h.Header, h.NewStart)
	}

	h, ok = fc.HunkForNewLine(21)
	if !ok {
		t.Fatal("HunkForNewLine(21): not found")
	}
	if h.Header != fc.Hunks[1].Header || h.NewStart != 21 {
		t.Errorf("HunkForNewLine(21) returned hunk %q start %d, want second hunk", h.Header, h.NewStart)
	}

	if _, ok := fc.HunkForNewLine(10); ok {
		t.Error("HunkForNewLine(10) = true, want false (line is between hunks)")
	}
	if _, ok := fc.HunkForNewLine(99); ok {
		t.Error("HunkForNewLine(99) = true, want false")
	}
	if _, ok := fc.HunkForNewLine(0); ok {
		t.Error("HunkForNewLine(0) = true, want false")
	}
}

func TestChangeSetFileByNewPath(t *testing.T) {
	fc := twoHunkFile()
	cs := ChangeSet{
		Files: []FileChange{
			fc,
			{OldPath: "old.txt", NewPath: "pkg/other.go", Kind: ChangeRenamed, Language: LangGo},
		},
	}
	got, ok := cs.FileByNewPath("pkg/app.go")
	if !ok {
		t.Fatal("FileByNewPath(pkg/app.go): not found")
	}
	if got.NewPath != "pkg/app.go" || got.Kind != ChangeModified {
		t.Errorf("FileByNewPath returned %+v", got)
	}
	if _, ok := cs.FileByNewPath("missing.go"); ok {
		t.Error("FileByNewPath(missing.go) = true, want false")
	}
	if _, ok := cs.FileByNewPath("old.txt"); ok {
		t.Error("FileByNewPath looks up NewPath, not OldPath")
	}
}

func TestChangeSetTotalChangedLines(t *testing.T) {
	cs := ChangeSet{Files: []FileChange{twoHunkFile()}}
	if got := cs.TotalChangedLines(); got != 2 {
		t.Errorf("TotalChangedLines = %d, want 2 (one added + one removed; context excluded)", got)
	}
	cs.Files = append(cs.Files, FileChange{
		NewPath: "b.go",
		Hunks: []Hunk{{
			Lines: []Line{
				{Kind: LineAdded, NewLine: 1, Text: "a"},
				{Kind: LineAdded, NewLine: 2, Text: "b"},
				{Kind: LineRemoved, OldLine: 1, Text: "c"},
				{Kind: LineContext, OldLine: 2, NewLine: 3, Text: "d"},
			},
		}},
	})
	if got := cs.TotalChangedLines(); got != 5 {
		t.Errorf("TotalChangedLines = %d, want 5", got)
	}
	empty := ChangeSet{}
	if got := empty.TotalChangedLines(); got != 0 {
		t.Errorf("empty ChangeSet TotalChangedLines = %d, want 0", got)
	}
}
