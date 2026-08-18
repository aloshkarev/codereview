package pipeline

import (
	"context"

	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

// Stage is one pipeline step. T14+ will add more implementations.
type Stage interface {
	Name() string
	Run(ctx context.Context, st *State) error
}

// State is the shared pipeline bag. Triage writes Plan and never findings.
type State struct {
	Change   *model.ChangeSet
	Analyzer []model.Finding
	LLM      []model.Finding
	Final    []model.Finding
	Plan     *Plan
	Notes    []string
}

// HunkRef identifies one hunk in a ChangeSet. Field order is the identity.
type HunkRef struct {
	FileIndex int            `json:"file_index"`
	HunkIndex int            `json:"hunk_index"`
	Path      string         `json:"path"`
	Language  model.Language `json:"language"`
}

type Pass struct {
	Ref    HunkRef         `json:"ref"`
	Class  rules.RiskClass `json:"class"`
	PackID string          `json:"pack_id"`
}

type DroppedPass struct {
	Pass   Pass    `json:"pass"`
	Reason string  `json:"reason"`
	Rank   RankKey `json:"rank"`
}

// RankKey is the deterministic budget key that caused a drop, so a
// consumer can audit why this pass lost to others.
type RankKey struct {
	LinterCount  int    `json:"linter_count"`
	MaxSeverity  int    `json:"max_severity"`
	ClassWeight  int    `json:"class_weight"`
	BlastRadius  int    `json:"blast_radius"`
	ChangedLines int    `json:"changed_lines"`
	Path         string `json:"path"`
	FileIndex    int    `json:"file_index"`
	HunkIndex    int    `json:"hunk_index"`
	Class        string `json:"class"`
}

type HunkPlan struct {
	Ref              HunkRef          `json:"ref"`
	Decisions        []ClassDecision  `json:"decisions"`
	Passes           []Pass           `json:"passes"`
	Degraded         bool             `json:"degraded"`
	ContextFreshness revctx.Freshness `json:"context_freshness"`
	UsedStaleContext bool             `json:"used_stale_context"`
	Notes            []string         `json:"notes,omitempty"`

	linterN int
	maxSev  int
	blastN  int
	changed int
}

type Plan struct {
	Hunks    []HunkPlan    `json:"hunks"`
	Dropped  []DroppedPass `json:"dropped"`
	Degraded bool          `json:"degraded"`
	Notes    []string      `json:"notes,omitempty"`
}
