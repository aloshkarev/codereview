package main

import (
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"gitlab.local/tools/codereview/internal/app"
)

func newDoctorCmd(flags *rootFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose configuration, analyzers, LLM, GitLab, store and grammars",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(flags.configPath)
			log := loggerFor(cfg, flags.logLevel)
			var res app.DoctorResult
			if err != nil {
				res = app.Doctor(cmd.Context(), nil, log)
				res.Checks = append([]app.Check{{
					Name:   "config",
					Detail: err.Error(),
				}}, withoutName(res.Checks, "config")...)
			} else {
				ctx, stop := interruptContext(cmd.Context())
				defer stop()
				res = app.Doctor(ctx, cfg, log)
			}
			printDoctor(res)
			if !res.OK {
				return &exitError{code: 1}
			}
			return nil
		},
	}
}

func withoutName(checks []app.Check, name string) []app.Check {
	out := make([]app.Check, 0, len(checks))
	for _, c := range checks {
		if c.Name == name {
			continue
		}
		out = append(out, c)
	}
	return out
}

func printDoctor(res app.DoctorResult) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STATUS\tCHECK\tDETAIL")
	for _, c := range res.Checks {
		status := "FAIL"
		switch {
		case c.Skipped:
			status = "SKIP"
		case c.OK:
			status = "ok"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", status, c.Name, c.Detail)
	}
	_ = w.Flush()
}
