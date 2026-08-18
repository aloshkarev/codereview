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

type Report struct {
	Findings    []model.Finding
	Summary     string
	Refs        model.DiffRefs
	ProjectPath string
	MRIID       int
	Stats       Stats
	GeneratedAt time.Time
	ToolVersion string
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
