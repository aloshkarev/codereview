package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

type Stats struct {
	TotalFindings    int                    `json:"total_findings"`
	BySeverity       map[model.Severity]int `json:"by_severity,omitempty"`
	ByOrigin         map[model.Origin]int   `json:"by_origin,omitempty"`
	FilesReviewed    int                    `json:"files_reviewed"`
	AnalyzersRun     []string               `json:"analyzers_run,omitempty"`
	AnalyzersSkipped []string               `json:"analyzers_skipped,omitempty"`
	LLMCalls         int                    `json:"llm_calls"`
	PromptTokens     int                    `json:"prompt_tokens"`
	CompletionTokens int                    `json:"completion_tokens"`
	Duration         time.Duration          `json:"duration_ns"`
}

const (
	// HonestyIncompleteRuleID is the renderer-only issue emitted when the
	// review did not fully examine the change. It is not a code finding
	// and is never stored in Report.Findings (that would trip ExceedsGate).
	HonestyIncompleteRuleID = "crev.review.incomplete"
	HonestyCappedRuleID     = "crev.review.capped"
	honestyPath             = ".crev/review"
)

// CappedFinding is a verified finding withheld by a per-file or total cap.
// It is not a rejection: the finding was real and the summary must say so.
type CappedFinding struct {
	Finding model.Finding `json:"finding"`
	Reason  string        `json:"reason"`
}

type Report struct {
	Findings    []model.Finding `json:"findings"`
	Summary     string          `json:"summary,omitempty"`
	Refs        model.DiffRefs  `json:"refs"`
	ProjectPath string          `json:"project_path,omitempty"`
	MRIID       int             `json:"mr_iid,omitempty"`
	Stats       Stats           `json:"stats"`
	GeneratedAt time.Time       `json:"generated_at"`
	ToolVersion string          `json:"tool_version,omitempty"`
	// Change is the merge-request diff. T19 uses it to set GitLab
	// discussion old_path on renames; renderers ignore it.
	Change *model.ChangeSet `json:"change,omitempty"`

	Degraded           bool            `json:"degraded"`
	Incomplete         bool            `json:"incomplete"`
	SummaryFallback    bool            `json:"summary_fallback,omitempty"`
	PassesPlanned      int             `json:"passes_planned"`
	PassesCompleted    int             `json:"passes_completed"`
	PassesFailed       int             `json:"passes_failed"`
	PassesDropped      int             `json:"passes_dropped"`
	TriageDropped      int             `json:"triage_dropped,omitempty"`
	UnconstrainedCalls int             `json:"unconstrained_calls,omitempty"`
	VerifyDegraded     bool            `json:"verify_degraded,omitempty"`
	ReviewDegraded     bool            `json:"review_degraded,omitempty"`
	CappedTotal        int             `json:"capped_total,omitempty"`
	CappedByFile       map[string]int  `json:"capped_by_file,omitempty"`
	Capped             []CappedFinding `json:"capped,omitempty"`
	Notes              []string        `json:"notes,omitempty"`
	GateFailed         bool            `json:"gate_failed"`
}

// MaxSeverity is the highest finding rank. An empty or nil report returns
// the zero Severity, whose Rank is below info, so "no findings" does not
// meet an info gate. A report that actually contains an info finding still
// returns info.
func (r *Report) MaxSeverity() model.Severity {
	if r == nil || len(r.Findings) == 0 {
		return ""
	}
	max := r.Findings[0].Severity
	for _, f := range r.Findings[1:] {
		if f.Severity.Rank() > max.Rank() {
			max = f.Severity
		}
	}
	return max
}

// ExceedsGate reports whether the highest finding severity meets failOn.
// "none" and the empty string disable the gate. Unparseable values return
// false and are not an error: failOn is already validated at config load.
func (r *Report) ExceedsGate(failOn string) bool {
	if failOn == "" || failOn == "none" {
		return false
	}
	sev, err := model.ParseSeverity(failOn)
	if err != nil {
		return false
	}
	return r.MaxSeverity().Rank() >= sev.Rank()
}

// FailsCommitStatus is the CI gate T19 should use. ExceedsGate stays
// findings-only. A degraded run fails when failOnDegraded is true so an
// all-fail review cannot publish as success.
func (r *Report) FailsCommitStatus(failOn string, failOnDegraded bool) bool {
	if r == nil {
		return false
	}
	if failOnDegraded && r.Degraded {
		return true
	}
	return r.ExceedsGate(failOn)
}

func honestyFindings(r *Report) []model.Finding {
	if r == nil {
		return nil
	}
	if r.Incomplete || r.Degraded {
		sev := model.SeverityMajor
		if r.Incomplete {
			sev = model.SeverityBlocker
		}
		title := honestyIncompleteTitle(r)
		return []model.Finding{honestyFinding(HonestyIncompleteRuleID, title, sev)}
	}
	if r.CappedTotal > 0 {
		title := fmt.Sprintf("crev withheld %d verified finding(s) under configured caps", r.CappedTotal)
		return []model.Finding{honestyFinding(HonestyCappedRuleID, title, model.SeverityInfo)}
	}
	return nil
}

func honestyIncompleteTitle(r *Report) string {
	return fmt.Sprintf("crev review incomplete: %d of %d planned passes completed; this is not a clean review",
		r.PassesCompleted, r.PassesPlanned)
}

func honestyFinding(rule, title string, sev model.Severity) model.Finding {
	return model.Finding{
		RuleID:      rule,
		Title:       title,
		Description: title,
		Severity:    sev,
		Path:        honestyPath,
		Line:        1,
		Fingerprint: model.ComputeFingerprint(rule, honestyPath, title),
	}
}

func renderFindings(r *Report) []model.Finding {
	return append(honestyFindings(r), findingsOf(r)...)
}

func marshalJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal report: %w", err)
	}
	return b, nil
}

func findingsOf(r *Report) []model.Finding {
	if r == nil {
		return nil
	}
	return r.Findings
}

func requireNonEmptyRuleIDs(findings []model.Finding) error {
	for i, f := range findings {
		if f.RuleID == "" {
			return fmt.Errorf("finding %d path %q: empty RuleID", i, f.Path)
		}
	}
	return nil
}

func repoRelPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	p = path.Clean(p)
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")
	if p == "." {
		return ""
	}
	return p
}

func positiveLine(n int) int {
	if n <= 0 {
		return 1
	}
	return n
}

// findingFingerprint returns Fingerprint, or SHA-256 of RuleID+Path+Title
// when Fingerprint is empty. GitLab Code Quality requires fingerprint to
// track an issue across commits, so an empty string must not be emitted.
func findingFingerprint(f model.Finding) string {
	if f.Fingerprint != "" {
		return f.Fingerprint
	}
	return model.ComputeFingerprint(f.RuleID, f.Path, f.Title)
}

// EncodeJSON serialises a report for `crev report` and `--format json`.
func EncodeJSON(r *Report) ([]byte, error) {
	if r == nil {
		return nil, fmt.Errorf("report json: nil report")
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("report json: %w", err)
	}
	b = append(b, '\n')
	return b, nil
}

// DecodeJSON loads a previously encoded report. Truncated or non-object
// input fails. A JSON object without a findings key is rejected so an
// empty `{}` cannot look like a clean empty review.
func DecodeJSON(raw []byte) (*Report, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, fmt.Errorf("report json: empty input")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("report json: %w", err)
	}
	if _, ok := probe["findings"]; !ok {
		return nil, fmt.Errorf("report json: missing findings (not a crev report, or truncated)")
	}
	var r Report
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("report json: %w", err)
	}
	return &r, nil
}
