package report

import (
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/version"
)

type sarifLog struct {
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name    string      `json:"name"`
	Version string      `json:"version,omitempty"`
	Rules   []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string       `json:"id"`
	ShortDescription sarifMessage `json:"shortDescription,omitempty"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level,omitempty"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           sarifRegion   `json:"region"`
}

type sarifArtifact struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
	EndLine   int `json:"endLine,omitempty"`
}

func SARIF(r *Report) ([]byte, error) {
	findings := renderFindings(r)
	if err := requireNonEmptyRuleIDs(findings); err != nil {
		return nil, err
	}
	rules := make([]sarifRule, 0)
	index := map[string]int{}
	for _, f := range findings {
		if _, ok := index[f.RuleID]; ok {
			continue
		}
		index[f.RuleID] = len(rules)
		rules = append(rules, sarifRule{
			ID:               f.RuleID,
			ShortDescription: sarifMessage{Text: f.Title},
		})
	}
	results := make([]sarifResult, 0, len(findings))
	for _, f := range findings {
		region := sarifRegion{StartLine: positiveLine(f.Line)}
		if f.EndLine > 0 {
			region.EndLine = f.EndLine
		}
		msg := f.Title
		if msg == "" {
			msg = f.Description
		}
		results = append(results, sarifResult{
			RuleID:    f.RuleID,
			RuleIndex: index[f.RuleID],
			Level:     sarifLevel(f.Severity),
			Message:   sarifMessage{Text: msg},
			Locations: []sarifLocation{{
				PhysicalLocation: sarifPhysical{
					ArtifactLocation: sarifArtifact{URI: repoRelPath(f.Path)},
					Region:           region,
				},
			}},
		})
	}
	doc := sarifLog{
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:    "crev",
				Version: version.Version,
				Rules:   rules,
			}},
			Results: results,
		}},
	}
	return marshalJSON(doc)
}

func sarifLevel(s model.Severity) string {
	switch s {
	case model.SeverityBlocker, model.SeverityCritical:
		return "error"
	case model.SeverityMajor:
		return "warning"
	default:
		return "note"
	}
}
