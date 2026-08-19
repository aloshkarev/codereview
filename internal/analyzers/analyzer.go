package analyzers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

type Request struct {
	RepoRoot  string
	Files     []string
	Languages []model.Language
}

type Result struct {
	Analyzer   string
	Findings   []model.Finding
	Skipped    bool
	SkipReason string
	Duration   time.Duration
	Err        error
	// Required is true when a failure must degrade the review. Optional
	// analyzers skip on a missing binary (Err stays nil); a required
	// analyzer that errors is not a clean complete run.
	Required bool
}

type Analyzer interface {
	Name() string
	Supports(lang model.Language) bool
	Run(ctx context.Context, req Request) (Result, error)
}

type OutputParser func(stdout, stderr []byte, req Request) ([]model.Finding, error)

type ParserRegistry map[string]OutputParser

func FromConfig(cfgs []config.Analyzer, parse ParserRegistry, log *slog.Logger) ([]Analyzer, error) {
	if log == nil {
		log = slog.Default()
	}
	out := make([]Analyzer, 0, len(cfgs))
	for _, cfg := range cfgs {
		parser, ok := parse[cfg.Format]
		if !ok {
			return nil, fmt.Errorf("analyzer %q: unknown format %q", cfg.Name, cfg.Format)
		}
		out = append(out, newCommandAnalyzer(cfg, parser, log))
	}
	return out, nil
}
