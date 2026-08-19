package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"gitlab.local/tools/codereview/internal/app"
	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/server"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

func newServeCmd(flags *rootFlags) *cobra.Command {
	var (
		addr      string
		workers   int
		queueSize int
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Listen for GitLab merge-request webhooks and run reviews",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(flags.configPath)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if cmd.Flags().Changed("addr") {
				cfg.Server.Addr = addr
			}
			if cmd.Flags().Changed("workers") {
				cfg.Server.Workers = &workers
			}
			if cmd.Flags().Changed("queue-size") {
				cfg.Server.QueueSize = &queueSize
			}
			if err := cfg.Validate(); err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			secretEnv := cfg.Server.SecretEnv()
			if os.Getenv(secretEnv) == "" {
				return &exitError{code: 2, msg: fmt.Sprintf("server: %s is empty; refusing to start with an unauthenticated webhook", secretEnv)}
			}
			log := loggerFor(cfg, flags.logLevel)
			if budget := cfg.WorstCaseReviewBudget(); cfg.Server.Timeout() < budget {
				log.Warn("server.job_timeout is shorter than the worst-case review budget; a large merge request will fail rather than finish every pass",
					"job_timeout", cfg.Server.Timeout().String(),
					"worst_case_budget", budget.String())
			}
			var srv *server.Server
			runner, closer, lookup, err := newServeRunner(cfg, log)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			defer func() {
				skipStore := srv != nil && srv.HasInFlightJobs()
				if srv != nil {
					_ = srv.Close()
					skipStore = srv.HasInFlightJobs()
				}
				closer(skipStore)
			}()
			srv, err = server.New(server.Config{
				Addr:           cfg.Server.ListenAddr(),
				SecretTokenEnv: secretEnv,
				Workers:        cfg.Server.WorkerCount(),
				QueueSize:      cfg.Server.QueueCap(),
				ShutdownGrace:  cfg.Server.Grace(),
				JobTimeout:     cfg.Server.Timeout(),
				MRStateLookup:  lookup,
			}, cfg, runner, log)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			ctx, stop := interruptContext(cmd.Context())
			defer stop()
			log.Info("listening", "addr", cfg.Server.ListenAddr(), "workers", cfg.Server.WorkerCount(), "gitlab_project", cfg.GitLab.Project, "mapped_projects", len(cfg.Server.Projects))
			if err := srv.Run(ctx); err != nil {
				return &exitError{code: 1, msg: err.Error()}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "", "listen address (default from config or :8080)")
	cmd.Flags().IntVar(&workers, "workers", 0, "review worker count (default from config or 2)")
	cmd.Flags().IntVar(&queueSize, "queue-size", 0, "bounded job queue size (default from config or 32)")
	return cmd
}

func newServeRunner(cfg *config.Config, log *slog.Logger) (server.Runner, func(skipStore bool), store.MRStateLookup, error) {
	parser := lang.NewParser()
	completer, err := llm.NewOpenAI(cfg.LLM, cfg.LLMAPIKey(os.Getenv), log)
	if err != nil {
		parser.Close()
		return nil, nil, nil, fmt.Errorf("serve llm: %w", err)
	}
	var gl *gitlab.Client
	if tok := cfg.GitLabToken(os.Getenv); tok != "" && cfg.GitLab.URL != "" {
		gl, err = gitlab.New(cfg.GitLab, tok)
		if err != nil {
			_ = completer.Close()
			parser.Close()
			return nil, nil, nil, fmt.Errorf("serve gitlab: %w", err)
		}
	}
	var st *store.Store
	if cfg.Store.EnabledStore() {
		st, err = store.OpenConfig(cfg.Store)
		if err != nil {
			_ = completer.Close()
			parser.Close()
			return nil, nil, nil, fmt.Errorf("serve store: %w", err)
		}
		st.SetLogger(log)
	}
	runner := func(ctx context.Context, project string, mrIID int) error {
		return app.ServeReview(ctx, cfg, project, mrIID, app.Deps{
			Completer: completer,
			Parser:    parser,
			GitLab:    gl,
			Store:     st,
		}, log)
	}
	closer := func(skipStore bool) {
		if skipStore {
			return
		}
		if st != nil {
			_ = st.Close()
		}
		_ = completer.Close()
		parser.Close()
	}
	var lookup store.MRStateLookup
	if gl != nil {
		lookup = func(ctx context.Context, project string, iid int) (store.MRState, error) {
			state, err := gl.MergeRequestState(ctx, project, iid)
			if err != nil {
				return "", err
			}
			return store.MRState(state), nil
		}
	}
	return runner, closer, lookup, nil
}
