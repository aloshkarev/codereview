package model

type Origin string

const (
	OriginAnalyzer Origin = "analyzer"
	OriginLLM      Origin = "llm"
)

func (o Origin) String() string { return string(o) }

// EvidenceSpan is a claim that Path lines StartLine..EndLine contain Snippet.
// Stage 5 verifies the claim mechanically.
type EvidenceSpan struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Snippet   string `json:"snippet"`
}

type Finding struct {
	RuleID      string         `json:"rule_id"`
	Category    string         `json:"category,omitempty"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Severity    Severity       `json:"severity"`
	Confidence  float64        `json:"confidence"`
	Origin      Origin         `json:"origin,omitempty"`
	Tool        string         `json:"tool,omitempty"`
	Path        string         `json:"path"`
	Line        int            `json:"line"`
	EndLine     int            `json:"end_line,omitempty"`
	OldLine     int            `json:"old_line,omitempty"`
	Evidence    []EvidenceSpan `json:"evidence,omitempty"`
	Suggestion  string         `json:"suggestion,omitempty"`
	CWE         string         `json:"cwe,omitempty"`
	Fingerprint string         `json:"fingerprint"`
	Verified    bool           `json:"verified"`
	VerifyNotes []string       `json:"verify_notes,omitempty"`
	// ContextFreshness is the label of the context pack handed to the
	// producing review pass. Empty for analyzer findings. T15 must not
	// raise confidence when this is not "fresh".
	ContextFreshness string `json:"context_freshness,omitempty"`
	// InlineEligible is set by aggregation: true only when the primary
	// line is an added line in the merge request diff. Out-of-diff
	// findings stay on the report so T19 can put them in the summary.
	InlineEligible bool `json:"inline_eligible"`
}
