package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

const (
	wipeFile = "pkg/f.go"
	wipeSrc  = "package p\n\nfunc Wipe(xs []int) {\n\tfor i := 0; i <= len(xs); i++ {\n\t\txs[i] = 0\n\t}\n}\n"
	wipeL4   = "for i := 0; i <= len(xs); i++ {"
	wipeL5   = "xs[i] = 0"
)

type memFiles map[string]string

func (m memFiles) ReadFile(path string) ([]byte, error) {
	s, ok := m[path]
	if !ok {
		return nil, fmt.Errorf("not found: %s", path)
	}
	return []byte(s), nil
}

func wipeFiles() memFiles {
	return memFiles{wipeFile: wipeSrc}
}

func wipeChange() *model.ChangeSet {
	return &model.ChangeSet{
		RepoRoot: ".",
		Files: []model.FileChange{{
			OldPath:  wipeFile,
			NewPath:  wipeFile,
			Kind:     model.ChangeModified,
			Language: model.LangGo,
			Hunks: []model.Hunk{{
				NewStart: 4,
				NewCount: 2,
				Lines: []model.Line{
					{Kind: model.LineContext, NewLine: 3, Text: "func Wipe(xs []int) {"},
					{Kind: model.LineAdded, NewLine: 4, Text: "\t" + wipeL4},
					{Kind: model.LineAdded, NewLine: 5, Text: "\t\t" + wipeL5},
					{Kind: model.LineContext, NewLine: 6, Text: "\t}"},
				},
			}},
		}},
	}
}

func correctnessReq() rules.EvidenceReq {
	return rules.EvidenceReq{
		RequireSpan:          true,
		SpanMustMatchFile:    true,
		PrimaryOnChangedLine: true,
		MinConfidence:        0.6,
		MinSpans:             1,
	}
}

func securityReq() rules.EvidenceReq {
	return rules.EvidenceReq{
		RequireSpan:          true,
		SpanMustMatchFile:    true,
		PrimaryOnChangedLine: true,
		MinConfidence:        0.6,
		MinSpans:             2,
		RequireSourceAndSink: true,
		AllowRedactedSnippet: true,
	}
}

func wipeFinding(title string, line int, snippet string) model.Finding {
	return model.Finding{
		RuleID:           "crev.correctness." + strings.ReplaceAll(strings.ToLower(title), " ", "-"),
		Category:         "correctness",
		Title:            title,
		Description:      title + " on the added loop",
		Severity:         model.SeverityMajor,
		Confidence:       0.82,
		Origin:           model.OriginLLM,
		Path:             wipeFile,
		Line:             line,
		EndLine:          line,
		Evidence:         []model.EvidenceSpan{{Path: wipeFile, StartLine: line, EndLine: line, Snippet: snippet}},
		Fingerprint:      model.ComputeFingerprint("crev.correctness."+strings.ReplaceAll(strings.ToLower(title), " ", "-"), wipeFile, snippet),
		ContextFreshness: string(revctx.FreshnessFresh),
	}
}

func testVerifyReview() config.Review {
	cfg := config.Default()
	return cfg.Review
}

func runVerify(t *testing.T, opts VerifyOptions, st *State) error {
	t.Helper()
	if opts.Registry == nil {
		opts.Registry = testRegistry(t)
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.Files == nil {
		opts.Files = wipeFiles()
	}
	if opts.Review.FailOn == "" && opts.Review.Passes == nil {
		opts.Review = testVerifyReview()
	}
	v := NewVerify(opts)
	return v.Run(context.Background(), st)
}

func newVerifyState(findings []model.Finding, analyzers []model.Finding) *State {
	cs := wipeChange()
	ref := HunkRef{FileIndex: 0, HunkIndex: 0, Path: wipeFile, Language: model.LangGo}
	records := []PassRecord{{
		Pass:             Pass{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"},
		Outcome:          OutcomeOK,
		Ran:              true,
		Findings:         len(findings),
		ContextFreshness: revctx.FreshnessFresh,
	}}
	return &State{
		Change:   cs,
		Analyzer: analyzers,
		LLM:      append([]model.Finding(nil), findings...),
		ReviewRun: &ReviewRun{
			Records: records,
		},
		Plan: &Plan{Hunks: []HunkPlan{{
			Ref:              ref,
			Passes:           []Pass{{Ref: ref, Class: rules.ClassCorrectness, PackID: "correctness"}},
			ContextFreshness: revctx.FreshnessFresh,
		}}},
	}
}

func upheldBody() string {
	return `{"verdict":"upheld","reason":"the quoted xs[i] = 0 is in the provided hunk and the bound is off-by-one"}`
}

func refutedBody() string {
	return `{"verdict":"refuted","reason":"xs[i] = 0 is a write the loop already bounds; the claim does not follow"}`
}

func uncertainBody() string {
	return `{"verdict":"uncertain","reason":"the provided hunk does not include the caller of Wipe"}`
}

func fakeCritic(body string) *llm.Fake {
	return llm.NewFake(map[string]string{"critic": body})
}

func rejectionReasons(st *State, ruleID string) []string {
	if st == nil || st.VerifyRun == nil {
		return nil
	}
	for _, r := range st.VerifyRun.Rejections {
		if r.Finding.RuleID == ruleID {
			return r.Reasons
		}
	}
	return nil
}

func survivorRuleIDs(st *State) []string {
	var ids []string
	for _, f := range st.LLM {
		ids = append(ids, f.RuleID)
	}
	return ids
}
