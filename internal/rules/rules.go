package rules

import (
	"encoding/json"
	"text/template"

	"gitlab.local/tools/codereview/internal/model"
)

// RiskClass is a closed taxonomy identifier. It is stable in config,
// stored findings, and reports. Triage (T12) must select from this set.
type RiskClass string

const (
	ClassCorrectness   RiskClass = "correctness"
	ClassConcurrency   RiskClass = "concurrency"
	ClassMemory        RiskClass = "memory"
	ClassErrorHandling RiskClass = "error_handling"
	ClassSecurity      RiskClass = "security"
	ClassAPIContract   RiskClass = "api_contract"
	ClassResource      RiskClass = "resource"
	ClassPerformance   RiskClass = "performance"
	ClassArchitecture  RiskClass = "architecture"
)

// AllRiskClasses returns the closed taxonomy in stable order.
func AllRiskClasses() []RiskClass {
	return []RiskClass{
		ClassCorrectness,
		ClassConcurrency,
		ClassMemory,
		ClassErrorHandling,
		ClassSecurity,
		ClassAPIContract,
		ClassResource,
		ClassPerformance,
	}
}

func knownRiskClass(c RiskClass) bool {
	switch c {
	case ClassCorrectness, ClassConcurrency, ClassMemory, ClassErrorHandling,
		ClassSecurity, ClassAPIContract, ClassResource, ClassPerformance,
		ClassArchitecture:
		return true
	default:
		return false
	}
}

// EvidenceReq is machine-checkable. T15's grounding checker enforces it;
// the model is not trusted to have followed the prompt.
type EvidenceReq struct {
	RequireSpan          bool    `json:"require_span"`
	SpanMustMatchFile    bool    `json:"span_must_match_file"`
	PrimaryOnChangedLine bool    `json:"primary_on_changed_line"`
	MinConfidence        float64 `json:"min_confidence"`
	MinSpans             int     `json:"min_spans"`
	RequireSourceAndSink bool    `json:"require_source_and_sink"`
	RequireCallerSite    bool    `json:"require_caller_site"`
	RequireHotPathReason bool    `json:"require_hot_path_reason"`
	// AllowRedactedSnippet is the T15 contract for the security pack's
	// secret/TLS shape: one evidence span whose snippet may replace the
	// secret literal with "***". T15 must accept that redaction (match
	// the left-hand side or the line after treating "***" as a stand-in).
	// Injection findings still need MinSpans verbatim source and sink
	// spans when RequireSourceAndSink is set.
	AllowRedactedSnippet bool `json:"allow_redacted_snippet"`
}

// Pack is one embedded review pass: risk class, optional language, prompts,
// schema, evidence rules, severity ceiling, and LLM role.
type Pack struct {
	ID          string
	Version     string
	RiskClass   RiskClass
	Title       string
	Languages   []model.Language
	Agnostic    bool
	Role        string
	SeverityCap model.Severity
	Evidence    EvidenceReq
	Schema      json.RawMessage

	enabled    bool
	schemaBase json.RawMessage
	sysTmpl    *template.Template
	userTmpl   *template.Template
}

// AppliesTo reports whether the pack may run for lang.
func (p *Pack) AppliesTo(lang model.Language) bool {
	if p == nil {
		return false
	}
	if p.Agnostic {
		return true
	}
	for _, l := range p.Languages {
		if l == lang {
			return true
		}
	}
	return false
}

func parseLanguage(s string) (model.Language, bool) {
	switch s {
	case "c":
		return model.LangC, true
	case "cpp":
		return model.LangCPP, true
	case "rust":
		return model.LangRust, true
	case "go":
		return model.LangGo, true
	case "python":
		return model.LangPython, true
	default:
		return "", false
	}
}
