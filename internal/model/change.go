package model

type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
	ChangeRenamed  ChangeKind = "renamed"
)

func (k ChangeKind) String() string { return string(k) }

type LineKind uint8

const (
	LineContext LineKind = iota
	LineAdded
	LineRemoved
)

// Line is one diff line. OldLine and NewLine are 1-based; zero means the line
// does not exist on that side.
type Line struct {
	Kind    LineKind
	OldLine int
	NewLine int
	Text    string
}

type Hunk struct {
	Header   string
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Lines    []Line
}

type FileChange struct {
	OldPath   string
	NewPath   string
	Kind      ChangeKind
	Language  Language
	Binary    bool
	Generated bool
	Vendored  bool
	Hunks     []Hunk
}

type DiffRefs struct {
	BaseSHA  string
	StartSHA string
	HeadSHA  string
}

type ChangeSet struct {
	Source       string
	RepoRoot     string
	ProjectPath  string
	MRIID        int
	Title        string
	Description  string
	SourceBranch string
	TargetBranch string
	Refs         DiffRefs
	Files        []FileChange
}

func (f *FileChange) AddedNewLines() []int {
	var out []int
	for _, h := range f.Hunks {
		for _, line := range h.Lines {
			if line.Kind == LineAdded {
				out = append(out, line.NewLine)
			}
		}
	}
	return out
}

func (f *FileChange) RemovedOldLines() []int {
	var out []int
	for _, h := range f.Hunks {
		for _, line := range h.Lines {
			if line.Kind == LineRemoved {
				out = append(out, line.OldLine)
			}
		}
	}
	return out
}

func (f *FileChange) HasNewLine(n int) bool {
	_, ok := f.HunkForNewLine(n)
	return ok
}

func (f *FileChange) HunkForNewLine(n int) (*Hunk, bool) {
	if n <= 0 {
		return nil, false
	}
	for i := range f.Hunks {
		for _, line := range f.Hunks[i].Lines {
			if line.NewLine == n {
				return &f.Hunks[i], true
			}
		}
	}
	return nil, false
}

func (c *ChangeSet) FileByNewPath(path string) (*FileChange, bool) {
	for i := range c.Files {
		if c.Files[i].NewPath == path {
			return &c.Files[i], true
		}
	}
	return nil, false
}

// TotalChangedLines counts added and removed lines across every file.
// Context lines are not changed lines.
func (c *ChangeSet) TotalChangedLines() int {
	n := 0
	for i := range c.Files {
		n += len(c.Files[i].AddedNewLines()) + len(c.Files[i].RemovedOldLines())
	}
	return n
}
