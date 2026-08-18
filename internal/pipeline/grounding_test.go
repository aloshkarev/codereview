package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

func TestGroundingAcceptsExactSnippet(t *testing.T) {
	f := wipeFinding("off-by-one", 5, wipeL5)
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if !got.Grounded {
		t.Fatalf("Grounded = false, reasons = %v", got.Reasons)
	}
	if len(got.Reasons) != 0 {
		t.Errorf("reasons = %v, want empty on accept", got.Reasons)
	}
}

func TestGroundingRejectsFabricatedPath(t *testing.T) {
	f := wipeFinding("ghost", 5, wipeL5)
	f.Path = "pkg/missing.go"
	f.Evidence[0].Path = "pkg/missing.go"
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("fabricated path was grounded")
	}
	if !hasReason(got.Reasons, ReasonPathNotInChangeSet) && !hasReason(got.Reasons, ReasonPathNotFound) {
		t.Errorf("reasons = %v, want path_not_in_changeset or path_not_found", got.Reasons)
	}
}

func TestGroundingRejectsLinePastEOF(t *testing.T) {
	f := wipeFinding("past-eof", 99, wipeL5)
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("line 99 was grounded")
	}
	if !hasReason(got.Reasons, ReasonLineOutOfRange) {
		t.Errorf("reasons = %v, want line_out_of_range", got.Reasons)
	}
}

func TestGroundingRejectsSpanMismatch(t *testing.T) {
	f := wipeFinding("mismatch", 5, "eval(user_input)")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("non-matching snippet was grounded")
	}
	if !hasReason(got.Reasons, ReasonSpanMismatch) {
		t.Errorf("reasons = %v, want span_mismatch", got.Reasons)
	}
}

func TestGroundingAcceptsWhitespaceNormalisedSnippet(t *testing.T) {
	f := wipeFinding("ws", 5, "xs[i]=0")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if !got.Grounded {
		t.Fatalf("whitespace-normalised snippet rejected, reasons = %v", got.Reasons)
	}
}

func TestGroundingRejectsSnippetMatchingElsewhereNotAtCitedLine(t *testing.T) {
	f := wipeFinding("wrong-line", 3, wipeL5)
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("snippet matching elsewhere was grounded at the cited line")
	}
	if !hasReason(got.Reasons, ReasonSpanMismatch) && !hasReason(got.Reasons, ReasonPrimaryNotOnChangedLine) {
		t.Errorf("reasons = %v, want span_mismatch (and/or primary_not_on_changed_line)", got.Reasons)
	}
}

func TestGroundingRejectsNoEvidence(t *testing.T) {
	f := wipeFinding("none", 5, wipeL5)
	f.Evidence = nil
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("finding with no spans was grounded")
	}
	if !hasReason(got.Reasons, ReasonNoEvidence) {
		t.Errorf("reasons = %v, want no_evidence", got.Reasons)
	}
}

func TestGroundingRejectsInvalidRange(t *testing.T) {
	f := wipeFinding("range", 5, wipeL5)
	f.Evidence[0].StartLine = 5
	f.Evidence[0].EndLine = 4
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("inverted range was grounded")
	}
	if !hasReason(got.Reasons, ReasonInvalidSpanRange) {
		t.Errorf("reasons = %v, want invalid_span_range", got.Reasons)
	}
}

func TestGroundingRejectsStartLineZero(t *testing.T) {
	f := wipeFinding("zero", 5, wipeL5)
	f.Evidence[0].StartLine = 0
	f.Evidence[0].EndLine = 0
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("start_line 0 was grounded")
	}
	if !hasReason(got.Reasons, ReasonInvalidSpanRange) {
		t.Errorf("reasons = %v, want invalid_span_range", got.Reasons)
	}
}

func TestGroundingAcceptsNumberedPrefixEcho(t *testing.T) {
	f := wipeFinding("prefix", 5, "0005| xs[i] = 0")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if !got.Grounded {
		t.Fatalf("NNNN| prefix snippet rejected, reasons = %v", got.Reasons)
	}
}

func TestGroundingAcceptsSnippetSubsetOfWiderRange(t *testing.T) {
	f := wipeFinding("subset", 5, wipeL5)
	f.Evidence[0].StartLine = 4
	f.Evidence[0].EndLine = 5
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if !got.Grounded {
		t.Fatalf("subset of wider range rejected, reasons = %v", got.Reasons)
	}
}

func TestGroundingRejectsTooFewSpans(t *testing.T) {
	req := correctnessReq()
	req.MinSpans = 2
	f := wipeFinding("one-span", 5, wipeL5)
	got := CheckGrounding(f, wipeFiles(), wipeChange(), req)
	if got.Grounded {
		t.Fatal("single span accepted when MinSpans=2")
	}
	if !hasReason(got.Reasons, ReasonTooFewSpans) {
		t.Errorf("reasons = %v, want too_few_spans", got.Reasons)
	}
}

func TestGroundingRejectsPrimaryOnContextLineWhenPackRequiresChanged(t *testing.T) {
	f := wipeFinding("context-line", 3, "func Wipe(xs []int) {")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if got.Grounded {
		t.Fatal("primary on context line was grounded")
	}
	if !hasReason(got.Reasons, ReasonPrimaryNotOnChangedLine) {
		t.Errorf("reasons = %v, want primary_not_on_changed_line", got.Reasons)
	}
}

func TestGroundingMarksOutOfDiffWhenPackDoesNotRequireChangedLine(t *testing.T) {
	req := correctnessReq()
	req.PrimaryOnChangedLine = false
	f := wipeFinding("context-keep", 3, "func Wipe(xs []int) {")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), req)
	if !got.Grounded {
		t.Fatalf("out-of-diff rejected when pack does not require changed line, reasons = %v", got.Reasons)
	}
	if !hasReason(got.Reasons, ReasonOutOfDiff) {
		t.Errorf("reasons = %v, want out-of-diff note", got.Reasons)
	}
}

func TestGroundingSecurityRedactedSecretShapeSurvivesWithOneSpan(t *testing.T) {
	src := "package p\n\nconst token = \"s3cret-value\"\n"
	files := memFiles{"auth.go": src}
	cs := &model.ChangeSet{Files: []model.FileChange{{
		NewPath:  "auth.go",
		OldPath:  "auth.go",
		Language: model.LangGo,
		Hunks: []model.Hunk{{
			Lines: []model.Line{{Kind: model.LineAdded, NewLine: 3, Text: "const token = \"s3cret-value\""}},
		}},
	}}}
	f := model.Finding{
		RuleID:   "crev.security.hardcoded-secret",
		Category: "security",
		Title:    "hardcoded secret",
		Path:     "auth.go",
		Line:     3,
		EndLine:  3,
		Evidence: []model.EvidenceSpan{{
			Path:      "auth.go",
			StartLine: 3,
			EndLine:   3,
			Snippet:   `const token = "***"`,
		}},
		Confidence: 0.9,
		Severity:   model.SeverityBlocker,
		Origin:     model.OriginLLM,
	}
	got := CheckGrounding(f, files, cs, securityReq())
	if !got.Grounded {
		t.Fatalf("redacted secret shape rejected, reasons = %v", got.Reasons)
	}
}

func TestGroundingSecurityInjectionShapeRequiresTwoSpans(t *testing.T) {
	src := "package p\n\nq := req.FormValue(\"q\")\n_, _ = db.Query(q)\n"
	files := memFiles{"db.go": src}
	cs := &model.ChangeSet{Files: []model.FileChange{{
		NewPath:  "db.go",
		OldPath:  "db.go",
		Language: model.LangGo,
		Hunks: []model.Hunk{{
			Lines: []model.Line{
				{Kind: model.LineAdded, NewLine: 3, Text: "q := req.FormValue(\"q\")"},
				{Kind: model.LineAdded, NewLine: 4, Text: "_, _ = db.Query(q)"},
			},
		}},
	}}}
	one := model.Finding{
		RuleID:     "crev.security.sql-injection",
		Category:   "security",
		Title:      "sql injection",
		Path:       "db.go",
		Line:       4,
		EndLine:    4,
		Confidence: 0.9,
		Severity:   model.SeverityBlocker,
		Origin:     model.OriginLLM,
		Evidence: []model.EvidenceSpan{{
			Path: "db.go", StartLine: 4, EndLine: 4, Snippet: "db.Query(q)",
		}},
	}
	got := CheckGrounding(one, files, cs, securityReq())
	if got.Grounded {
		t.Fatal("injection shape with one span was grounded")
	}
	if !hasReason(got.Reasons, ReasonTooFewSpans) {
		t.Errorf("reasons = %v, want too_few_spans", got.Reasons)
	}

	two := one
	two.Evidence = []model.EvidenceSpan{
		{Path: "db.go", StartLine: 3, EndLine: 3, Snippet: "req.FormValue(\"q\")"},
		{Path: "db.go", StartLine: 4, EndLine: 4, Snippet: "db.Query(q)"},
	}
	got = CheckGrounding(two, files, cs, securityReq())
	if !got.Grounded {
		t.Fatalf("injection shape with two spans rejected, reasons = %v", got.Reasons)
	}
}

func TestOSFileReaderRejectsPathEscape(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ok.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.go")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := OSFileReader{Root: root}
	if _, err := r.ReadFile("../secret.go"); err == nil {
		t.Fatal("expected error for ../ escape")
	}
	if _, err := r.ReadFile(outside); err == nil {
		t.Fatal("expected error for absolute path")
	}
	if _, err := r.ReadFile("ok.go"); err != nil {
		t.Fatalf("ok.go: %v", err)
	}
}

func TestOSFileReaderRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "out.go")
	if err := os.WriteFile(outside, []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.go")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlink not supported")
	}
	r := OSFileReader{Root: root}
	if _, err := r.ReadFile("link.go"); err == nil {
		t.Fatal("expected error for symlink leaving root")
	}
}

func TestGroundingReasonsAreStableTokens(t *testing.T) {
	tokens := []string{
		ReasonNoEvidence,
		ReasonTooFewSpans,
		ReasonPathNotInChangeSet,
		ReasonPathNotFound,
		ReasonPathEscapesRoot,
		ReasonLineOutOfRange,
		ReasonInvalidSpanRange,
		ReasonSpanMismatch,
		ReasonPrimaryNotOnChangedLine,
		ReasonOutOfDiff,
	}
	for _, tok := range tokens {
		if tok == "" || containsSpaceOrUpper(tok) {
			t.Errorf("token %q is not a stable machine-readable reason", tok)
		}
	}
}

func containsSpaceOrUpper(s string) bool {
	for _, r := range s {
		if r == ' ' || r >= 'A' && r <= 'Z' {
			return true
		}
	}
	return false
}

func TestGroundingDoesNotUseModel(t *testing.T) {
	_ = rules.EvidenceReq{}
	f := wipeFinding("off-by-one", 5, wipeL5)
	got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
	if !got.Grounded {
		t.Fatalf("expected grounded, got %v", got.Reasons)
	}
}
