package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/analyzers/adapters"
	"gitlab.local/tools/codereview/internal/config"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/pipeline"
	"gitlab.local/tools/codereview/internal/publish"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/rules"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitdiff"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

// Review runs ingest → analyzers → index → triage → review → architecture →
// verify → aggregate → publish. Architecture sits before verify so T17
// findings are grounded; the T20 brief listed verify then architecture, which
// would skip that path.
func Review(ctx context.Context, cfg *config.Config, opts ReviewOptions, log *slog.Logger) (*report.Report, publish.Outcome, error) {
	var out publish.Outcome
	if log == nil {
		log = slog.Default()
	}
	if cfg == nil {
		return nil, out, fmt.Errorf("review: nil config")
	}
	if opts.MRIID != 0 && opts.DiffRange != "" {
		return nil, out, fmt.Errorf("review: specify only one of --mr and --diff")
	}
	if opts.MRIID == 0 && opts.DiffRange == "" {
		return nil, out, fmt.Errorf("review: specify --mr IID or --diff A..B")
	}
	if err := ctx.Err(); err != nil {
		return nil, out, fmt.Errorf("review: %w", err)
	}

	start := time.Now()
	if opts.RequireRepoRoot && strings.TrimSpace(opts.RepoRoot) == "" {
		return nil, out, fmt.Errorf("review: repo root is required")
	}
	repoRoot := opts.RepoRoot
	if repoRoot == "" {
		repoRoot = "."
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, out, fmt.Errorf("review repo: %w", err)
	}
	dry := opts.DryRun || cfg.Publish.DryRun

	cs, err := ingest(ctx, cfg, opts, absRoot)
	if err != nil {
		return nil, out, err
	}
	// Dry-run still ingests: --mr GETs the merge request (a read).
	// --diff uses local git and never constructs a GitLab client.
	if cs.RepoRoot == "" {
		cs.RepoRoot = absRoot
	}

	parser := opts.Deps.Parser
	if parser == nil {
		parser = lang.NewParser()
		defer parser.Close()
	}

	idx := opts.Deps.Index
	if idx == nil && !opts.Deps.SkipIndex {
		idx, err = revctx.BuildIndex(ctx, cs.RepoRoot, parser, revctx.IndexOptions{})
		if err != nil {
			return nil, out, fmt.Errorf("pipeline stage index: %w", err)
		}
	}

	provider := opts.Deps.Provider
	if provider == nil {
		provider, err = buildProvider(cfg, parser, idx, log)
		if err != nil {
			return nil, out, err
		}
		if provider != nil {
			defer func() { _ = provider.Close() }()
		}
	}

	completer := opts.Deps.Completer
	if completer == nil {
		c, err := llm.NewOpenAI(cfg.LLM, cfg.LLMAPIKey(os.Getenv), log)
		if err != nil {
			return nil, out, fmt.Errorf("review llm: %w", err)
		}
		completer = c
		defer func() { _ = completer.Close() }()
	}

	anList := opts.Deps.Analyzers
	if anList == nil {
		anList, err = analyzers.FromConfig(cfg.Analyzers, adapters.Registry(), log)
		if err != nil {
			return nil, out, fmt.Errorf("review analyzers: %w", err)
		}
	}

	st := &pipeline.State{Change: cs}
	runAnalyzers(ctx, anList, st, log)
	if err := ctx.Err(); err != nil {
		return nil, out, fmt.Errorf("review: %w", err)
	}

	reg, err := rules.Load()
	if err != nil {
		return nil, out, fmt.Errorf("review rules: %w", err)
	}
	if err := reg.Apply(cfg.Review); err != nil {
		return nil, out, fmt.Errorf("review rules: %w", err)
	}

	stages := opts.Deps.Stages
	if stages == nil {
		stages = []pipeline.Stage{
			pipeline.NewTriage(pipeline.Options{
				Client: completer, Registry: reg, Review: cfg.Review, Index: idx, Log: log,
			}),
			pipeline.NewReview(pipeline.ReviewOptions{
				Client: completer, Registry: reg, Provider: provider, Parser: parser,
				Review: cfg.Review, MaxTokens: cfg.Context.MaxTokens, Log: log,
			}),
			pipeline.NewArchitecture(idx, provider, completer, parser, *cfg, log),
			pipeline.NewVerify(pipeline.VerifyOptions{
				Client: completer, Registry: reg, Files: pipeline.OSFileReader{Root: cs.RepoRoot},
				Review: cfg.Review, MaxTokens: cfg.Context.MaxTokens, Log: log, Index: idx,
			}),
			pipeline.NewAggregate(completer, idx, cfg.Review, log),
		}
	}
	for _, s := range stages {
		if opts.Deps.StageNames != nil {
			*opts.Deps.StageNames = append(*opts.Deps.StageNames, s.Name())
		}
		if err := s.Run(ctx, st); err != nil {
			return nil, out, fmt.Errorf("pipeline stage %s: %w", s.Name(), err)
		}
	}
	if st.Report == nil {
		return nil, out, fmt.Errorf("review: aggregate produced no report")
	}
	st.Report.Stats.Duration = time.Since(start)

	if dry {
		return st.Report, out, nil
	}
	return publishReport(ctx, cfg, opts, st.Report, log)
}

func ingest(ctx context.Context, cfg *config.Config, opts ReviewOptions, repoRoot string) (*model.ChangeSet, error) {
	if opts.DiffRange != "" {
		cs, err := gitdiff.Ingest(ctx, repoRoot, opts.DiffRange, gitdiff.Options{
			MaxFiles: cfg.Review.MaxFilesReviewed,
		})
		if err != nil {
			return nil, fmt.Errorf("pipeline stage ingest: %w", err)
		}
		return cs, nil
	}
	project := ResolveProject(opts.Project, cfg.GitLab.Project, os.Getenv("CI_PROJECT_PATH"))
	if project == "" {
		return nil, fmt.Errorf("review: project is empty (set --project, gitlab.project, or CI_PROJECT_PATH)")
	}
	if err := cfg.RequireGitLabURL(); err != nil {
		return nil, fmt.Errorf("review: %w", err)
	}
	cl := opts.Deps.GitLab
	if cl == nil {
		var err error
		cl, err = gitlab.New(cfg.GitLab, cfg.GitLabToken(os.Getenv))
		if err != nil {
			return nil, fmt.Errorf("review gitlab: %w", err)
		}
	}
	cs, err := cl.FetchMergeRequest(ctx, project, opts.MRIID)
	if err != nil {
		return nil, fmt.Errorf("pipeline stage ingest: %w", err)
	}
	return cs, nil
}

func runAnalyzers(ctx context.Context, list []analyzers.Analyzer, st *pipeline.State, log *slog.Logger) {
	if len(list) == 0 {
		return
	}
	files, langs := changedFiles(st.Change)
	results := analyzers.NewRunner(list, 4, log).Run(ctx, analyzers.Request{
		RepoRoot:  st.Change.RepoRoot,
		Files:     files,
		Languages: langs,
	})
	var runNames, skipNames []string
	for _, r := range results {
		if r.Skipped {
			skipNames = append(skipNames, r.Analyzer)
			st.Notes = append(st.Notes, fmt.Sprintf("analyzer %s: skipped: %s", r.Analyzer, r.SkipReason))
			continue
		}
		if r.Err != nil {
			skipNames = append(skipNames, r.Analyzer)
			st.Notes = append(st.Notes, fmt.Sprintf("analyzer %s: %v", r.Analyzer, r.Err))
			if r.Required {
				st.AnalyzerDegraded = true
			}
			continue
		}
		runNames = append(runNames, r.Analyzer)
		st.Analyzer = append(st.Analyzer, r.Findings...)
	}
	st.Stats.AnalyzersRun = runNames
	st.Stats.AnalyzersSkipped = skipNames
}

func changedFiles(cs *model.ChangeSet) ([]string, []model.Language) {
	if cs == nil {
		return nil, nil
	}
	files := make([]string, 0, len(cs.Files))
	seenLang := map[model.Language]struct{}{}
	var langs []model.Language
	for i := range cs.Files {
		f := cs.Files[i]
		p := f.NewPath
		if f.Kind == model.ChangeDeleted || p == "" {
			p = f.OldPath
		}
		if p != "" {
			files = append(files, p)
		}
		if f.Language == "" || f.Language == model.LangOther {
			continue
		}
		if _, ok := seenLang[f.Language]; ok {
			continue
		}
		seenLang[f.Language] = struct{}{}
		langs = append(langs, f.Language)
	}
	return files, langs
}

func buildProvider(cfg *config.Config, parser *lang.Parser, idx *revctx.Index, log *slog.Logger) (revctx.Provider, error) {
	providers := []revctx.Provider{revctx.NewBuiltin(parser, idx)}
	for _, p := range cfg.Context.Providers {
		if !p.Enabled || p.Type != "mcp" {
			continue
		}
		mcp, err := revctx.NewMCP(p, log)
		if err != nil {
			return nil, fmt.Errorf("review mcp %s: %w", p.Name, err)
		}
		providers = append(providers, mcp)
	}
	if len(providers) == 1 {
		return providers[0], nil
	}
	return revctx.Multi(providers...), nil
}

func publishReport(ctx context.Context, cfg *config.Config, opts ReviewOptions, rep *report.Report, log *slog.Logger) (*report.Report, publish.Outcome, error) {
	var out publish.Outcome
	if opts.DiffRange != "" {
		paths, err := publish.WriteArtifacts(rep, cfg.Publish.Artifacts)
		out.ArtifactsWritten = paths
		if err != nil {
			return rep, out, fmt.Errorf("review artifacts: %w", err)
		}
		return rep, out, nil
	}
	pub := opts.Deps.Publisher
	if pub == nil {
		st := opts.Deps.Store
		if st == nil && cfg.Store.EnabledStore() {
			opened, err := store.OpenConfig(cfg.Store)
			if err != nil {
				return rep, out, fmt.Errorf("review store: %w", err)
			}
			opened.SetLogger(log)
			defer func() { _ = opened.Close() }()
			st = opened
		}
		cl := opts.Deps.GitLab
		if cl == nil {
			var err error
			cl, err = gitlab.New(cfg.GitLab, cfg.GitLabToken(os.Getenv))
			if err != nil {
				return rep, out, fmt.Errorf("review gitlab: %w", err)
			}
		}
		pub = publish.NewGitLab(cl, st, cfg.Publish, log)
	}
	out, err := pub.Publish(ctx, rep)
	if err != nil {
		return rep, out, fmt.Errorf("review publish: %w", err)
	}
	return rep, out, nil
}

// ExitCode is the CI gate. 0 below the gate on a complete run, 1 at or above
// it or when the run is degraded/incomplete, 2 for a missing report or an
// unknown --fail-on value. Degraded is never 0: a tenth of the diff with no
// findings is not a clean review.
func ExitCode(rep *report.Report, failOn string) int {
	if rep == nil {
		return 2
	}
	failOn = strings.ToLower(strings.TrimSpace(failOn))
	if !knownFailOn(failOn) {
		return 2
	}
	if rep.Degraded || rep.Incomplete {
		return 1
	}
	if rep.ExceedsGate(failOn) {
		return 1
	}
	return 0
}

func knownFailOn(s string) bool {
	switch s {
	case "", "none", "info", "minor", "major", "critical", "blocker":
		return true
	default:
		return false
	}
}
