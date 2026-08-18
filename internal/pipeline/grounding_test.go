package pipeline

import (
	"os"
	"path/filepath"
	"strings"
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

func TestGroundingSecurityInjectionTwoSpansStillGrounds(t *testing.T) {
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
	if !got.Grounded {
		t.Fatalf("one matching sink span is shape B (LHS-only residual); reasons = %v", got.Reasons)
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

func TestGroundingSecurityTLSOffShapeSurvivesWithOneSpan(t *testing.T) {
	src := "package p\n\nfunc cfg() *tls.Config {\n\treturn &tls.Config{InsecureSkipVerify: true}\n}\n"
	files := memFiles{"tls.go": src}
	cs := &model.ChangeSet{Files: []model.FileChange{{
		NewPath:  "tls.go",
		OldPath:  "tls.go",
		Language: model.LangGo,
		Hunks: []model.Hunk{{
			Lines: []model.Line{
				{Kind: model.LineAdded, NewLine: 4, Text: "\treturn &tls.Config{InsecureSkipVerify: true}"},
			},
		}},
	}}}
	f := model.Finding{
		RuleID:     "crev.security.tls-off",
		Category:   "security",
		Title:      "TLS verification disabled",
		Path:       "tls.go",
		Line:       4,
		EndLine:    4,
		Confidence: 0.9,
		Severity:   model.SeverityBlocker,
		Origin:     model.OriginLLM,
		Evidence: []model.EvidenceSpan{{
			Path:      "tls.go",
			StartLine: 4,
			EndLine:   4,
			Snippet:   "InsecureSkipVerify: true",
		}},
	}
	got := CheckGrounding(f, files, cs, securityReq())
	if !got.Grounded {
		t.Fatalf("TLS-off one-span flag rejected, reasons = %v", got.Reasons)
	}
	if hasReason(got.Reasons, ReasonTooFewSpans) {
		t.Errorf("TLS-off must not be recorded as too_few_spans: %v", got.Reasons)
	}
}

func TestGroundingRejectsWildcardRedaction(t *testing.T) {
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
	base := model.Finding{
		RuleID:     "crev.security.sql-injection",
		Category:   "security",
		Title:      "sql injection",
		Path:       "db.go",
		Line:       4,
		EndLine:    4,
		Confidence: 0.9,
		Severity:   model.SeverityBlocker,
		Origin:     model.OriginLLM,
	}
	for _, snip := range []string{"***", "db.Query(q)***"} {
		f := base
		f.Evidence = []model.EvidenceSpan{{Path: "db.go", StartLine: 4, EndLine: 4, Snippet: snip}}
		got := CheckGrounding(f, files, cs, securityReq())
		if got.Grounded {
			t.Errorf("snippet %q grounded (wildcard launder)", snip)
		}
		if !hasReason(got.Reasons, ReasonSpanMismatch) && !hasReason(got.Reasons, ReasonTooFewSpans) {
			t.Errorf("snippet %q reasons = %v, want span_mismatch or too_few_spans", snip, got.Reasons)
		}
	}
}

func TestGroundingRejectsShortAndIntraTokenSnippets(t *testing.T) {
	cited := wipeL5
	for _, sn := range []string{"0", "i", "=", "{", "=0", "s[i]", "[", "]", "x", "s"} {
		if spanMatches(sn, cited, false) {
			t.Errorf("snippet %q matched %q", sn, cited)
		}
		f := wipeFinding("short", 5, sn)
		got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
		if got.Grounded {
			t.Errorf("snippet %q was grounded", sn)
		}
		if !hasReason(got.Reasons, ReasonSpanMismatch) {
			t.Errorf("snippet %q reasons = %v, want span_mismatch", sn, got.Reasons)
		}
	}
	if spanMatches("len(xs)", wipeL4, false) {
		// residual: a real 7-rune substring of the for-line still grounds
	} else {
		t.Error("len(xs) on the for-line is the MinSpans=1 residual and must still match")
	}
}

func TestGroundingAcceptsShortestLegitimateSpan(t *testing.T) {
	if !spanMatches("if(!p)", "if(!p) return;", false) {
		t.Fatal("if(!p) is the shortest legitimate span (6 runes) and must match")
	}
	if !spanMatches("free(p)", "free(p);", false) {
		t.Fatal("free(p) must match")
	}
}

func TestGroundingAcceptsShortCallOpening(t *testing.T) {
	for _, tc := range []struct{ snip, cited string }{
		{"eval(", "result = eval(user_input)"},
		{"exec(", "exec(compiled, globals())"},
		{"open(", "f = open(path, \"w\")"},
		{"gets(", "gets(buf);"},
	} {
		if !spanMatches(tc.snip, tc.cited, false) {
			t.Errorf("%q did not match cited %q", tc.snip, tc.cited)
		}
	}
	if spanMatches("eval(", "xs[i] = 0", false) {
		t.Fatal("eval( must not match a line that has no such call")
	}
	if spanMatches("eval(", "myeval(user)", false) {
		t.Fatal("eval( must not match inside a longer identifier")
	}
	if spanMatches("eval", "eval(user_input)", false) {
		t.Fatal("bare identifier eval is a fragment, not a call opening")
	}
	if spanMatches("abs(", "n = abs(x)", false) {
		t.Fatal("abs( is a 3-letter callee and must stay below the call-opening bar")
	}
	if spanMatches("i(", "i(xs)", false) {
		t.Fatal("i( is a one-letter callee and must not ground")
	}
}

func TestGroundingCallOpeningOnAddedLine(t *testing.T) {
	src := "def run(src):\n    return eval(src)\n"
	files := memFiles{"app.py": src}
	cs := &model.ChangeSet{Files: []model.FileChange{{
		NewPath:  "app.py",
		OldPath:  "app.py",
		Language: model.LangPython,
		Hunks: []model.Hunk{{
			Lines: []model.Line{{Kind: model.LineAdded, NewLine: 2, Text: "    return eval(src)"}},
		}},
	}}}
	f := model.Finding{
		RuleID:     "crev.security.eval",
		Category:   "security",
		Title:      "eval of attacker input",
		Path:       "app.py",
		Line:       2,
		EndLine:    2,
		Confidence: 0.9,
		Severity:   model.SeverityBlocker,
		Origin:     model.OriginLLM,
		Evidence:   []model.EvidenceSpan{{Path: "app.py", StartLine: 2, EndLine: 2, Snippet: "eval("}},
	}
	got := CheckGrounding(f, files, cs, securityReq())
	if !got.Grounded {
		t.Fatalf("eval( on the added line rejected, reasons = %v", got.Reasons)
	}
	f.Evidence[0].StartLine = 1
	f.Evidence[0].EndLine = 1
	got = CheckGrounding(f, files, cs, securityReq())
	if got.Grounded {
		t.Fatal("eval( cited at a line without the call was grounded")
	}
	if !hasReason(got.Reasons, ReasonSpanMismatch) {
		t.Errorf("reasons = %v, want span_mismatch", got.Reasons)
	}
}

func TestTooLenientProbesStillRejected(t *testing.T) {
	cited := wipeL5
	for _, sn := range []string{"0", "i", "=", "{", "=0", "s[i]", "***", "db.Query(q)***"} {
		if spanMatches(sn, cited, true) {
			t.Errorf("too-lenient snippet %q matched the wipe line", sn)
		}
	}
	src := "package p\n\nq := req.FormValue(\"q\")\n_, _ = db.Query(q)\n"
	files := memFiles{"db.go": src}
	cs := &model.ChangeSet{Files: []model.FileChange{{
		NewPath: "db.go", OldPath: "db.go", Language: model.LangGo,
		Hunks: []model.Hunk{{Lines: []model.Line{
			{Kind: model.LineAdded, NewLine: 4, Text: "_, _ = db.Query(q)"},
		}}},
	}}}
	for _, sn := range []string{"***", "db.Query(q)***"} {
		f := model.Finding{
			RuleID: "crev.security.sql-injection", Category: "security",
			Path: "db.go", Line: 4, EndLine: 4, Origin: model.OriginLLM,
			Evidence: []model.EvidenceSpan{{Path: "db.go", StartLine: 4, EndLine: 4, Snippet: sn}},
		}
		got := CheckGrounding(f, files, cs, securityReq())
		if got.Grounded {
			t.Errorf("wildcard %q grounded", sn)
		}
	}
}

func TestGroundingAcceptsWeakModelPunctuation(t *testing.T) {
	cases := []string{
		wipeL5 + ";",
		"+" + wipeL5,
		"+ " + wipeL5,
		"xs[i] = \u201c0\u201d",
	}
	for _, sn := range cases {
		f := wipeFinding("punct", 5, sn)
		got := CheckGrounding(f, wipeFiles(), wipeChange(), correctnessReq())
		if !got.Grounded {
			t.Errorf("snippet %q rejected, reasons = %v", sn, got.Reasons)
		}
	}
}

func TestGroundingPunctuationNormDoesNotReopenShortMatch(t *testing.T) {
	for _, sn := range []string{"+0", "{;", "\u201ci\u201d", ";"} {
		if spanMatches(sn, wipeL5, false) {
			t.Errorf("punctuation-normalised %q matched", sn)
		}
	}
}

func TestGroundingRejectionOmitsOutOfDiffKeepNote(t *testing.T) {
	req := correctnessReq()
	req.PrimaryOnChangedLine = false
	f := wipeFinding("mismatch", 3, "eval(user_input)")
	got := CheckGrounding(f, wipeFiles(), wipeChange(), req)
	if got.Grounded {
		t.Fatal("mismatched snippet was grounded")
	}
	if hasReason(got.Reasons, ReasonOutOfDiff) {
		t.Errorf("rejection reasons include keep-note out-of-diff: %v", got.Reasons)
	}
	if !hasReason(got.Reasons, ReasonSpanMismatch) {
		t.Errorf("reasons = %v, want span_mismatch", got.Reasons)
	}
}

func TestGroundingCorrectnessDoesNotInheritArchitectureOutOfChangeSet(t *testing.T) {
	root := defaultArchRepo(t)
	files := memFiles{
		archAPIPath:    archAPIFile(),
		archCallerPath: archCallerFile(),
	}
	f := model.Finding{
		RuleID:      "crev.correctness.off-by-one",
		Category:    "correctness",
		Title:       "ghost caller",
		Description: "a correctness finding citing an architecture-shaped evidence req",
		Severity:    model.SeverityMajor,
		Confidence:  0.9,
		Path:        archCallerPath,
		Line:        6,
		EndLine:     6,
		Evidence: []model.EvidenceSpan{
			{Path: archAPIPath, StartLine: 5, EndLine: 5, Snippet: archOpenSig},
			{Path: archCallerPath, StartLine: 6, EndLine: 6, Snippet: strings.TrimSpace(archCallerLine)},
		},
	}
	reg := testRegistry(t)
	pack, ok := reg.Pack("architecture")
	if !ok {
		t.Fatal("architecture pack missing")
	}
	got := CheckGrounding(f, files, archChange(root), pack.Evidence)
	if got.Grounded {
		t.Fatal("correctness finding inherited architecture out-of-changeset relaxation")
	}
	if !hasReason(got.Reasons, ReasonPathNotInChangeSet) {
		t.Errorf("reasons = %v, want %s", got.Reasons, ReasonPathNotInChangeSet)
	}
}

func TestCompactIEqualsZeroIsNotASubstring(t *testing.T) {
	if spanMatches("i=0", wipeL5, false) {
		t.Fatal("i=0 must not match inside xs[i]=0 (] sits between i and =)")
	}
}
