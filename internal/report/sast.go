package report

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/version"
)

const gitlabTimeLayout = "2006-01-02T15:04:05"

var cwePattern = regexp.MustCompile(`(?i)^(?:cwe-)?([0-9]+)$`)

// GitLab's schema constrains version to ^[0-9]+\.[0-9]+\.[0-9]+$. A well-shaped
// version still does not prove the running GitLab instance vendors that schema
// version — that has to be confirmed against the instance.
var sastSchemaVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

const sastDescriptionMaxRunes = 1048576

type sastDocument struct {
	Version         string     `json:"version"`
	Scan            sastScan   `json:"scan"`
	Vulnerabilities []sastVuln `json:"vulnerabilities"`
}

type sastScan struct {
	Analyzer  sastTool          `json:"analyzer"`
	Scanner   sastTool          `json:"scanner"`
	Type      string            `json:"type"`
	Status    string            `json:"status"`
	StartTime string            `json:"start_time"`
	EndTime   string            `json:"end_time"`
	Messages  []sastScanMessage `json:"messages,omitempty"`
}

type sastScanMessage struct {
	Level string `json:"level"`
	Value string `json:"value"`
}

type sastTool struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Version string         `json:"version"`
	Vendor  sastVendorName `json:"vendor"`
}

type sastVendorName struct {
	Name string `json:"name"`
}

type sastVuln struct {
	ID          string           `json:"id"`
	Name        string           `json:"name,omitempty"`
	Description string           `json:"description,omitempty"`
	Severity    string           `json:"severity"`
	Solution    string           `json:"solution,omitempty"`
	Identifiers []sastIdent      `json:"identifiers"`
	Location    sastFileLocation `json:"location"`
}

type sastIdent struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	URL   string `json:"url,omitempty"`
}

type sastFileLocation struct {
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

func SAST(r *Report, schemaVersion string) ([]byte, error) {
	schemaVersion = strings.TrimSpace(schemaVersion)
	if schemaVersion == "" {
		return nil, fmt.Errorf("sast schema version is required")
	}
	if !sastSchemaVersionPattern.MatchString(schemaVersion) {
		return nil, fmt.Errorf("sast schema version %q does not match ^[0-9]+\\.[0-9]+\\.[0-9]+$", schemaVersion)
	}
	if r == nil || r.GeneratedAt.IsZero() {
		return nil, fmt.Errorf("sast GeneratedAt is zero")
	}
	findings := renderFindings(r)
	if err := requireNonEmptyRuleIDs(findings); err != nil {
		return nil, err
	}
	vulns := make([]sastVuln, 0, len(findings))
	for _, f := range findings {
		vulns = append(vulns, sastVulnerability(f))
	}
	start, end := sastScanWindow(r)
	crev := sastTool{
		ID:      "crev",
		Name:    "crev",
		Version: version.Version,
		Vendor:  sastVendorName{Name: "crev"},
	}
	doc := sastDocument{
		Version: schemaVersion,
		Scan: sastScan{
			Analyzer:  crev,
			Scanner:   crev,
			Type:      "sast",
			Status:    "success",
			StartTime: start,
			EndTime:   end,
			Messages:  sastScanMessages(r),
		},
		Vulnerabilities: vulns,
	}
	return marshalJSON(doc)
}

func sastScanMessages(r *Report) []sastScanMessage {
	if r == nil {
		return nil
	}
	if r.Incomplete || r.Degraded {
		return []sastScanMessage{{Level: "warn", Value: honestyIncompleteTitle(r)}}
	}
	if r.CappedTotal > 0 {
		return []sastScanMessage{{
			Level: "warn",
			Value: fmt.Sprintf("crev withheld %d verified finding(s) under configured caps", r.CappedTotal),
		}}
	}
	return nil
}

func sastScanWindow(r *Report) (start, end string) {
	generated := timeUTC(r)
	duration := time.Duration(0)
	if r != nil {
		duration = r.Stats.Duration
	}
	return generated.Format(gitlabTimeLayout), generated.Add(duration).Format(gitlabTimeLayout)
}

func timeUTC(r *Report) time.Time {
	if r == nil || r.GeneratedAt.IsZero() {
		return time.Time{}.UTC()
	}
	return r.GeneratedAt.UTC()
}

func sastVulnerability(f model.Finding) sastVuln {
	name := f.Title
	if name == "" {
		name = f.RuleID
	}
	desc := f.Description
	if desc == "" {
		desc = f.Title
	}
	ids := []sastIdent{{
		Type:  "crev_rule_id",
		Name:  f.RuleID,
		Value: f.RuleID,
	}}
	if cwe, ok := cweIdentifier(f.CWE); ok {
		ids = append(ids, cwe)
	}
	start := positiveLine(f.Line)
	end := f.EndLine
	if end <= 0 {
		end = start
	}
	loc := sastFileLocation{
		File:      repoRelPath(f.Path),
		StartLine: start,
		EndLine:   end,
	}
	return sastVuln{
		ID:          vulnerabilityID(findingFingerprint(f)),
		Name:        truncateRunes(name, 255),
		Description: truncateRunes(desc, sastDescriptionMaxRunes),
		Severity:    sastSeverity(f.Severity),
		Solution:    truncateRunes(f.Suggestion, 7000),
		Identifiers: ids,
		Location:    loc,
	}
}

func sastSeverity(s model.Severity) string {
	switch s {
	case model.SeverityInfo:
		return "Info"
	case model.SeverityMinor:
		return "Low"
	case model.SeverityMajor:
		return "Medium"
	case model.SeverityCritical:
		return "High"
	case model.SeverityBlocker:
		return "Critical"
	default:
		// model.Severity is closed; Unknown exists only for values we cannot map.
		return "Unknown"
	}
}

// vulnerabilityID is a stable UUID-shaped id derived from the fingerprint,
// not a random UUID, so re-renders of the same finding match. GitLab requires
// a UUID-shaped string. When the fingerprint has fewer than 32 hex characters
// it is hashed with SHA-256 first so the result is never malformed.
func vulnerabilityID(fingerprint string) string {
	src := strings.ToLower(fingerprint)
	if len(src) < 32 || !isHex(src[:32]) {
		sum := sha256.Sum256([]byte(fingerprint))
		src = hex.EncodeToString(sum[:])
	}
	h := src[:32]
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func cweIdentifier(raw string) (sastIdent, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sastIdent{}, false
	}
	m := cwePattern.FindStringSubmatch(raw)
	if m == nil {
		return sastIdent{}, false
	}
	n := m[1]
	return sastIdent{
		Type:  "cwe",
		Name:  "CWE-" + n,
		Value: n,
		URL:   "https://cwe.mitre.org/data/definitions/" + n + ".html",
	}, true
}

func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
