package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"gitlab.local/tools/codereview/internal/report"
)

func newReportCmd(flags *rootFlags) *cobra.Command {
	var (
		format  string
		outPath string
	)
	cmd := &cobra.Command{
		Use:   "report FILE",
		Short: "Re-render a stored JSON report as markdown, codequality, or sast",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch strings.ToLower(format) {
			case "markdown", "codequality", "sast":
			default:
				return &exitError{code: 2, msg: fmt.Sprintf("unknown --format %q (want markdown, codequality, or sast)", format)}
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			rep, err := report.DecodeJSON(raw)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			schemaVersion := ""
			if strings.EqualFold(format, "sast") {
				cfg, err := loadConfig(flags.configPath)
				if err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
				schemaVersion = cfg.Publish.Artifacts.SASTSchemaVersion
			}
			blob, err := renderReport(rep, format, schemaVersion)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if outPath != "" {
				if err := writeAtomic(outPath, blob); err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
				return nil
			}
			if _, err := os.Stdout.Write(blob); err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "markdown", "output format: markdown, codequality, sast")
	cmd.Flags().StringVar(&outPath, "out", "", "write the rendered report to this path")
	return cmd
}
