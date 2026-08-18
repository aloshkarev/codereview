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
	RuleID      string
	Category    string
	Title       string
	Description string
	Severity    Severity
	Confidence  float64
	Origin      Origin
	Tool        string
	Path        string
	Line        int
	EndLine     int
	OldLine     int
	Evidence    []EvidenceSpan
	Suggestion  string
	CWE         string
	Fingerprint string
	Verified    bool
	VerifyNotes []string
	// ContextFreshness is the label of the context pack handed to the
	// producing review pass. Empty for analyzer findings. T15 must not
	// raise confidence when this is not "fresh".
	ContextFreshness string
	// InlineEligible is set by aggregation: true only when the primary
	// line is an added line in the merge request diff. Out-of-diff
	// findings stay on the report so T19 can put them in the summary.
	InlineEligible bool
}
