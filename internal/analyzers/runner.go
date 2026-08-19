package analyzers

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

type Runner struct {
	analyzers   []Analyzer
	concurrency int
	log         *slog.Logger
}

func NewRunner(analyzers []Analyzer, concurrency int, log *slog.Logger) *Runner {
	// A non-positive limit would make the semaphore channel unusable and deadlock.
	if concurrency < 1 {
		concurrency = 1
	}
	if log == nil {
		log = slog.Default()
	}
	return &Runner{analyzers: analyzers, concurrency: concurrency, log: log}
}

func (r *Runner) Run(ctx context.Context, req Request) []Result {
	results := make([]Result, len(r.analyzers))
	sem := make(chan struct{}, r.concurrency)
	var wg sync.WaitGroup
	for i, a := range r.analyzers {
		if reason, skip := skipLanguage(a, req); skip {
			results[i] = Result{
				Analyzer:   a.Name(),
				Skipped:    true,
				SkipReason: reason,
			}
			r.log.Debug("analyzer skipped", "analyzer", a.Name(), "reason", results[i].SkipReason)
			continue
		}
		wg.Add(1)
		go func(i int, a Analyzer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = r.runOne(ctx, a, req)
		}(i, a)
	}
	wg.Wait()
	sort.Slice(results, func(i, j int) bool {
		return results[i].Analyzer < results[j].Analyzer
	})
	return results
}

// skipLanguage reports why an analyzer must not run. An empty request
// language list is "no matching language", not "unrestricted": that is
// how an empty diff (and a diff of only unknown extensions) used to
// invoke every linter. An analyzer whose own language list is empty is
// unrestricted and still runs when the request names at least one language.
func skipLanguage(a Analyzer, req Request) (reason string, skip bool) {
	if len(req.Files) == 0 {
		return "no files", true
	}
	if len(req.Languages) == 0 {
		return "no matching language", true
	}
	if supportsAny(a, req.Languages) {
		return "", false
	}
	return "unsupported language", true
}

func supportsAny(a Analyzer, langs []model.Language) bool {
	for _, lang := range langs {
		if a.Supports(lang) {
			return true
		}
	}
	return false
}

func (r *Runner) runOne(ctx context.Context, a Analyzer, req Request) (res Result) {
	start := time.Now()
	defer func() {
		if rec := recover(); rec != nil {
			res = Result{
				Analyzer: a.Name(),
				Err:      fmt.Errorf("analyzer %s panicked: %v", a.Name(), rec),
			}
			r.log.Warn("analyzer panicked", "analyzer", a.Name(), "panic", rec)
		}
		res.Duration = time.Since(start)
		if res.Analyzer == "" {
			res.Analyzer = a.Name()
		}
	}()
	out, err := a.Run(ctx, req)
	res = out
	if err != nil && res.Err == nil {
		res.Err = err
	}
	if res.Skipped {
		r.log.Debug("analyzer skipped", "analyzer", res.Analyzer, "reason", res.SkipReason)
	} else if res.Err != nil {
		r.log.Warn("analyzer failed", "analyzer", res.Analyzer, "err", res.Err)
	}
	return res
}
