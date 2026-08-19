package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"gitlab.local/tools/codereview/internal/app"
)

func newReviewCmd(flags *rootFlags) *cobra.Command {
	var (
		project string
		mrIID   int
		diff    string
		repo    string
		dryRun  bool
		format  string
		outPath string
		failOn  string
	)
	cmd := &cobra.Command{
		Use:   "review",
		Short: "Run the review pipeline on a merge request or a local diff",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if mrIID != 0 && diff != "" {
				return &exitError{code: 2, msg: "specify only one of --mr and --diff"}
			}
			if mrIID == 0 && diff == "" {
				return &exitError{code: 2, msg: "specify --mr IID or --diff A..B"}
			}
			if failOn != "" && !knownFailOnFlag(failOn) {
				return &exitError{code: 2, msg: fmt.Sprintf("unknown --fail-on %q (want none, info, minor, major, critical, or blocker)", failOn)}
			}
			if failOn != "" {
				failOn = strings.ToLower(failOn)
			}
			switch strings.ToLower(format) {
			case "", "text", "json", "markdown":
			default:
				return &exitError{code: 2, msg: fmt.Sprintf("unknown --format %q (want text, json, or markdown)", format)}
			}

			cfg, err := loadConfig(flags.configPath)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if failOn != "" {
				cfg.Review.FailOn = failOn
			} else {
				failOn = cfg.Review.FailOn
			}
			log := loggerFor(cfg, flags.logLevel)
			ctx, stop := interruptContext(cmd.Context())
			defer stop()

			rep, _, err := app.Review(ctx, cfg, app.ReviewOptions{
				ConfigPath: flags.configPath,
				Project:    project,
				MRIID:      mrIID,
				DiffRange:  diff,
				RepoRoot:   repo,
				DryRun:     dryRun,
				Format:     format,
			}, log)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			blob, err := renderReport(rep, format, cfg.Publish.Artifacts.SASTSchemaVersion)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if outPath != "" {
				if err := writeAtomic(outPath, blob); err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
			} else {
				if _, err := os.Stdout.Write(blob); err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
			}
			code := app.ExitCode(rep, failOn)
			if code != 0 {
				return &exitError{code: code}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "GitLab project path (flag > config > CI_PROJECT_PATH)")
	cmd.Flags().IntVar(&mrIID, "mr", 0, "merge request IID")
	cmd.Flags().StringVar(&diff, "diff", "", "local git revision range A..B")
	cmd.Flags().StringVar(&repo, "repo", ".", "repository root")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "run the pipeline and write nothing (no store, artifacts, or publish HTTP). --mr still GETs the merge request; --diff makes no GitLab call")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text, json, markdown")
	cmd.Flags().StringVar(&outPath, "out", "", "write the formatted report to this path")
	cmd.Flags().StringVar(&failOn, "fail-on", "", "severity gate (default from config)")
	return cmd
}

func knownFailOnFlag(s string) bool {
	switch strings.ToLower(s) {
	case "none", "info", "minor", "major", "critical", "blocker":
		return true
	default:
		return false
	}
}
