package app

import (
	"io"

	"gitlab.local/tools/codereview/internal/analyzers"
	revctx "gitlab.local/tools/codereview/internal/context"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/pipeline"
	"gitlab.local/tools/codereview/internal/publish"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

// ReviewOptions is the CLI/webhook input to a review run. Format and Out
// are owned by cmd/crev; Review itself does not write them.
type ReviewOptions struct {
	ConfigPath string
	Project    string
	MRIID      int
	DiffRange  string
	RepoRoot   string
	DryRun     bool
	Format     string
	Out        io.Writer
	Deps       Deps
	// RequireRepoRoot refuses the implicit "." default. Webhook jobs
	// must pass an explicit checkout; defaulting to cwd is how a
	// review of one project published another tree's source.
	RequireRepoRoot bool
}

// Deps overrides production assembly. Nil fields are constructed from
// config. T21's webhook server calls Review the same way: inject what a
// test or host already owns, leave the rest to assemble.
type Deps struct {
	Completer  llm.Completer
	Analyzers  []analyzers.Analyzer
	Provider   revctx.Provider
	Parser     *lang.Parser
	Index      *revctx.Index
	SkipIndex  bool
	GitLab     *gitlab.Client
	Store      *store.Store
	Publisher  publish.Publisher
	Stages     []pipeline.Stage
	StageNames *[]string
}

type DoctorResult struct {
	Checks []Check
	OK     bool
}

type Check struct {
	Name    string
	OK      bool
	Detail  string
	Skipped bool
}

// ResolveProject is flag, then config, then CI_PROJECT_PATH.
func ResolveProject(flag, cfgProject, ciProjectPath string) string {
	if flag != "" {
		return flag
	}
	if cfgProject != "" {
		return cfgProject
	}
	return ciProjectPath
}
