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
	Kind    LineKind `json:"kind"`
	OldLine int      `json:"old_line,omitempty"`
	NewLine int      `json:"new_line,omitempty"`
	Text    string   `json:"text"`
}

type Hunk struct {
	Header   string `json:"header,omitempty"`
	OldStart int    `json:"old_start"`
	OldCount int    `json:"old_count"`
	NewStart int    `json:"new_start"`
	NewCount int    `json:"new_count"`
	Lines    []Line `json:"lines,omitempty"`
}

type FileChange struct {
	OldPath   string     `json:"old_path"`
	NewPath   string     `json:"new_path"`
	Kind      ChangeKind `json:"kind"`
	Language  Language   `json:"language,omitempty"`
	Binary    bool       `json:"binary,omitempty"`
	Generated bool       `json:"generated,omitempty"`
	Vendored  bool       `json:"vendored,omitempty"`
	Hunks     []Hunk     `json:"hunks,omitempty"`
}

type DiffRefs struct {
	BaseSHA  string `json:"base_sha"`
	StartSHA string `json:"start_sha"`
	HeadSHA  string `json:"head_sha"`
}

type ChangeSet struct {
	Source       string       `json:"source,omitempty"`
	RepoRoot     string       `json:"repo_root,omitempty"`
	ProjectPath  string       `json:"project_path,omitempty"`
	MRIID        int          `json:"mr_iid,omitempty"`
	Title        string       `json:"title,omitempty"`
	Description  string       `json:"description,omitempty"`
	SourceBranch string       `json:"source_branch,omitempty"`
	TargetBranch string       `json:"target_branch,omitempty"`
	Refs         DiffRefs     `json:"refs"`
	Files        []FileChange `json:"files,omitempty"`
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
