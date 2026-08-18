package report

import "gitlab.local/tools/codereview/internal/model"

type codeClimateIssue struct {
	Description string              `json:"description"`
	CheckName   string              `json:"check_name"`
	Fingerprint string              `json:"fingerprint"`
	Severity    string              `json:"severity"`
	Location    codeClimateLocation `json:"location"`
}

type codeClimateLocation struct {
	Path  string           `json:"path"`
	Lines codeClimateLines `json:"lines"`
}

type codeClimateLines struct {
	Begin int `json:"begin"`
}

func CodeClimate(r *Report) ([]byte, error) {
	findings := findingsOf(r)
	issues := make([]codeClimateIssue, 0, len(findings))
	for _, f := range findings {
		issues = append(issues, codeClimateIssue{
			Description: f.Title,
			CheckName:   f.RuleID,
			Fingerprint: findingFingerprint(f),
			Severity:    codeClimateSeverity(f.Severity),
			Location: codeClimateLocation{
				Path:  repoRelPath(f.Path),
				Lines: codeClimateLines{Begin: positiveLine(f.Line)},
			},
		})
	}
	return marshalJSON(issues)
}

func codeClimateSeverity(s model.Severity) string {
	if s.Valid() {
		return string(s)
	}
	return string(model.SeverityInfo)
}

func findingsOf(r *Report) []model.Finding {
	if r == nil {
		return nil
	}
	return r.Findings
}
