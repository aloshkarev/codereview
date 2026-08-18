package sarif

import (
	"net/url"
	"strings"
)

// Diagnostic is one SARIF result after rule/level/URI resolution and before
// repository-relative path handling.
type Diagnostic struct {
	Tool    string
	RuleID  string
	Level   string
	Message string
	Path    string
	Line    int
	EndLine int
}

func Diagnostics(doc Log) ([]Diagnostic, error) {
	var out []Diagnostic
	for _, run := range doc.Runs {
		tool := strings.TrimSpace(run.Tool.Driver.Name)
		rules := run.Tool.Driver.Rules
		for _, res := range run.Results {
			path, line, endLine := resultLocation(res)
			if path == "" {
				continue
			}
			out = append(out, Diagnostic{
				Tool:    tool,
				RuleID:  resolveRuleID(res, rules),
				Level:   resolveLevel(res, rules),
				Message: res.Message.Text,
				Path:    path,
				Line:    line,
				EndLine: endLine,
			})
		}
	}
	return out, nil
}

func resolveRuleID(res Result, rules []Rule) string {
	if id := strings.TrimSpace(res.RuleID); id != "" {
		return id
	}
	if res.RuleIndex != nil {
		i := *res.RuleIndex
		if i >= 0 && i < len(rules) {
			return strings.TrimSpace(rules[i].ID)
		}
	}
	return ""
}

func resolveLevel(res Result, rules []Rule) string {
	if lvl := strings.TrimSpace(res.Level); lvl != "" {
		return lvl
	}
	if rule := matchingRule(res, rules); rule != nil {
		if lvl := strings.TrimSpace(rule.DefaultConfiguration.Level); lvl != "" {
			return lvl
		}
	}
	return "warning"
}

func matchingRule(res Result, rules []Rule) *Rule {
	if id := strings.TrimSpace(res.RuleID); id != "" {
		for i := range rules {
			if rules[i].ID == id {
				return &rules[i]
			}
		}
	}
	if res.RuleIndex != nil {
		i := *res.RuleIndex
		if i >= 0 && i < len(rules) {
			return &rules[i]
		}
	}
	return nil
}

func resultLocation(res Result) (path string, line, endLine int) {
	if len(res.Locations) == 0 {
		return "", 0, 0
	}
	loc := res.Locations[0].PhysicalLocation
	path = stripFileURI(loc.ArtifactLocation.URI)
	line = loc.Region.StartLine
	endLine = loc.Region.EndLine
	return path, line, endLine
}

func stripFileURI(uri string) string {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return ""
	}
	if strings.HasPrefix(uri, "file:") {
		u, err := url.Parse(uri)
		if err == nil && u.Path != "" {
			return u.Path
		}
		uri = strings.TrimPrefix(uri, "file://")
		uri = strings.TrimPrefix(uri, "file:")
	}
	if decoded, err := url.PathUnescape(uri); err == nil {
		return decoded
	}
	return uri
}
