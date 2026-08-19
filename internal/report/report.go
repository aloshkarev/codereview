package report

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

type Stats struct {
	TotalFindings    int
	BySeverity       map[model.Severity]int
	ByOrigin         map[model.Origin]int
	FilesReviewed    int
	AnalyzersRun     []string
	AnalyzersSkipped []string
	LLMCalls         int
	PromptTokens     int
	CompletionTokens int
	Duration         time.Duration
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
	Finding model.Finding
	Reason  string
}

type Report struct {
	Findings    []model.Finding
	Summary     string
	Refs        model.DiffRefs
	ProjectPath string
	MRIID       int
	Stats       Stats
	GeneratedAt time.Time
	ToolVersion string
	// Change is the merge-request diff. T19 uses it to set GitLab
	// discussion old_path on renames; renderers ignore it.
	Change *model.ChangeSet

	Degraded           bool
	Incomplete         bool
	SummaryFallback    bool
	PassesPlanned      int
	PassesCompleted    int
	PassesFailed       int
	PassesDropped      int
	TriageDropped      int
	UnconstrainedCalls int
	VerifyDegraded     bool
	ReviewDegraded     bool
	CappedTotal        int
	CappedByFile       map[string]int
	Capped             []CappedFinding
	Notes              []string
	GateFailed         bool
}

func (r *Report) MaxSeverity() model.Severity {
	max := model.SeverityInfo
	if r == nil {
		return max
	}
	for _, f := range r.Findings {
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
