package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/obs"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/version"
)

type rootFlags struct {
	configPath string
	logLevel   string
}

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string {
	if e == nil {
		return ""
	}
	return e.msg
}

func main() {
	root := newRoot()
	if err := root.Execute(); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			if ee.msg != "" {
				fmt.Fprintln(os.Stderr, ee.msg)
			}
			os.Exit(ee.code)
		}
		fmt.Fprintln(os.Stderr, err)
		if isUnknownCommand(err) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	var flags rootFlags
	root := &cobra.Command{
		Use:           "crev",
		Short:         "AI code-review agent for GitLab merge requests",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.PersistentFlags().StringVar(&flags.configPath, "config", "configs/crev.yaml", "path to configuration file")
	root.PersistentFlags().StringVar(&flags.logLevel, "log-level", "", "log level (debug, info, warn, error)")
	root.AddCommand(newVersionCmd())
	root.AddCommand(newReviewCmd(&flags))
	root.AddCommand(newDoctorCmd(&flags))
	root.AddCommand(newReportCmd(&flags))
	root.AddCommand(newServeCmd(&flags))
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(version.String())
		},
	}
}

func isUnknownCommand(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "unknown command")
}

func loadConfig(path string) (*config.Config, error) {
	return config.LoadWithEnv(path, os.Getenv)
}

func loggerFor(cfg *config.Config, logLevel string) *slog.Logger {
	level := "info"
	format := "text"
	if cfg != nil {
		if cfg.Log.Level != "" {
			level = cfg.Log.Level
		}
		if cfg.Log.Format != "" {
			format = cfg.Log.Format
		}
	}
	if logLevel != "" {
		level = logLevel
	}
	return obs.NewLogger(level, format)
}

func interruptContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	f, err := os.CreateTemp(dir, ".crev-out-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func renderReport(rep *report.Report, format, schemaVersion string) ([]byte, error) {
	switch strings.ToLower(format) {
	case "", "text", "markdown":
		return []byte(report.Markdown(rep)), nil
	case "json":
		return report.EncodeJSON(rep)
	case "codequality":
		return report.CodeClimate(rep)
	case "sast":
		if schemaVersion == "" {
			schemaVersion = "15.2.1"
		}
		return report.SAST(rep, schemaVersion)
	default:
		return nil, fmt.Errorf("unknown format %q (want text, json, markdown, codequality, or sast)", format)
	}
}
