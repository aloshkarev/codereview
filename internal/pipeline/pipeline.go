package pipeline

import (
	"context"

	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/rules"
)

// Stage is one pipeline step. Review is T14; T15+ add more implementations.
type Stage interface {
	Name() string
	Run(ctx context.Context, st *State) error
}

// State is the shared pipeline bag. Triage writes Plan and never findings.
// Review writes candidate LLM findings and ReviewRun; it does not verify.
type State struct {
	Change    *model.ChangeSet
	Analyzer  []model.Finding
	LLM       []model.Finding
	Final     []model.Finding
	Plan      *Plan
	ReviewRun *ReviewRun
	VerifyRun *VerifyRun
	Notes     []string
	Summary   string
	Stats     report.Stats
	Report    *report.Report
	// AnalyzerDegraded is set when a required analyzer returns Err.
	// Aggregate copies it onto Report.Degraded so the run cannot look clean.
	AnalyzerDegraded bool
}

type PassOutcome string

const (
	OutcomeOK            PassOutcome = "ok"
	OutcomeSchemaInvalid PassOutcome = "schema_invalid"
	OutcomeTimeout       PassOutcome = "timeout"
	OutcomeCancelled     PassOutcome = "cancelled"
	OutcomeError         PassOutcome = "error"
	OutcomePanic         PassOutcome = "panic"
	OutcomeDropped       PassOutcome = "dropped"
)

type PassRecord struct {
	Pass             Pass             `json:"pass"`
	Outcome          PassOutcome      `json:"outcome"`
	Ran              bool             `json:"ran"`
	Findings         int              `json:"findings"`
	Usage            llm.Usage        `json:"usage"`
	Unconstrained    bool             `json:"unconstrained"`
	Tier             llm.Tier         `json:"tier,omitempty"`
	ContextFreshness revctx.Freshness `json:"context_freshness"`
	Reason           string           `json:"reason,omitempty"`
	// DroppedFindings counts model findings skipped because severity
	// was not a documented rank. It is not a T12 budget drop. A
	// non-zero count means the pass is not a clean empty review.
	DroppedFindings int `json:"dropped_findings,omitempty"`
}

// ReviewRun is the complete per-run record: every planned pass, every
// triage drop, and whether the plan was already degraded. A fully-failed
// review still produces this object so an operator can see that nothing
// was examined.
type ReviewRun struct {
	Records  []PassRecord  `json:"records"`
	Dropped  []DroppedPass `json:"dropped,omitempty"`
	Degraded bool          `json:"degraded"`
	Notes    []string      `json:"notes,omitempty"`
	Usage    llm.Usage     `json:"usage"`
}

// Rejection is one dropped candidate. Reasons are stable machine-readable
// tokens so an operator can tell a line-out-of-range from a span mismatch.
type Rejection struct {
	Finding model.Finding `json:"finding"`
	Stage   string        `json:"stage"`
	Reasons []string      `json:"reasons"`
	// CriticReason is a capped, secret-scrubbed excerpt of a usable
	// refute so critic_refuted is debuggable. Empty on other tokens.
	CriticReason string `json:"critic_reason,omitempty"`
}

// VerifyRun is the T15 record: every rejection, critic degradation, and
// usage. Survivors live on State.LLM with Verified=true.
type VerifyRun struct {
	Rejections []Rejection `json:"rejections"`
	Degraded   bool        `json:"degraded"`
	Notes      []string    `json:"notes,omitempty"`
	Usage      llm.Usage   `json:"usage"`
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
