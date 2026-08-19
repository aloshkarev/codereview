package analyzers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

type fakeAnalyzer struct {
	name  string
	langs []model.Language
	run   func(ctx context.Context, req Request) (Result, error)
}

func (f fakeAnalyzer) Name() string { return f.name }

func (f fakeAnalyzer) Supports(lang model.Language) bool {
	if len(f.langs) == 0 {
		return true
	}
	return slices.Contains(f.langs, lang)
}

func (f fakeAnalyzer) Run(ctx context.Context, req Request) (Result, error) {
	return f.run(ctx, req)
}

func okFake(name string) fakeAnalyzer {
	return fakeAnalyzer{
		name: name,
		run: func(context.Context, Request) (Result, error) {
			return Result{Analyzer: name, Findings: []model.Finding{{Title: name}}}, nil
		},
	}
}

func goReq() Request {
	return Request{Files: []string{"a.go"}, Languages: []model.Language{model.LangGo}}
}

func TestRunnerReturnsSortedResultsForEveryAnalyzer(t *testing.T) {
	r := NewRunner([]Analyzer{okFake("zebra"), okFake("alpha"), okFake("mid")}, 4, testLog())
	results := r.Run(context.Background(), goReq())
	if len(results) != 3 {
		t.Fatalf("len = %d, want 3", len(results))
	}
	got := []string{results[0].Analyzer, results[1].Analyzer, results[2].Analyzer}
	want := []string{"alpha", "mid", "zebra"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	for _, res := range results {
		if res.Err != nil {
			t.Errorf("%s: Err = %v", res.Analyzer, res.Err)
		}
		if res.Skipped {
			t.Errorf("%s: skipped unexpectedly", res.Analyzer)
		}
		if len(res.Findings) != 1 || res.Findings[0].Title != res.Analyzer {
			t.Errorf("%s: findings = %v", res.Analyzer, res.Findings)
		}
	}
}

func TestRunnerKeepsErrorResultsAndDoesNotFailTheRun(t *testing.T) {
	bad := fakeAnalyzer{
		name: "broken",
		run: func(context.Context, Request) (Result, error) {
			return Result{Analyzer: "broken"}, fmt.Errorf("tool crashed")
		},
	}
	r := NewRunner([]Analyzer{okFake("ok"), bad}, 2, testLog())
	results := r.Run(context.Background(), goReq())
	if len(results) != 2 {
		t.Fatalf("len = %d, want 2", len(results))
	}
	if results[0].Analyzer != "broken" {
		t.Fatalf("first = %q, want broken (sorted)", results[0].Analyzer)
	}
	if results[0].Err == nil || !strings.Contains(results[0].Err.Error(), "tool crashed") {
		t.Errorf("broken.Err = %v, want tool crashed", results[0].Err)
	}
	if results[1].Analyzer != "ok" || results[1].Err != nil {
		t.Errorf("ok result = %+v", results[1])
	}
}

func TestRunnerCancelsAnalyzerPastDeadline(t *testing.T) {
	slow := fakeAnalyzer{
		name: "slow",
		run: func(ctx context.Context, _ Request) (Result, error) {
			<-ctx.Done()
			return Result{Analyzer: "slow"}, ctx.Err()
		},
	}
	r := NewRunner([]Analyzer{slow}, 1, testLog())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	results := r.Run(ctx, goReq())
	elapsed := time.Since(start)
	if elapsed > 400*time.Millisecond {
		t.Fatalf("Run took %s, want a small multiple of the 50ms deadline", elapsed)
	}
	if len(results) != 1 {
		t.Fatalf("len = %d, want 1", len(results))
	}
	if results[0].Analyzer != "slow" {
		t.Errorf("Analyzer = %q", results[0].Analyzer)
	}
	if !errors.Is(results[0].Err, context.DeadlineExceeded) {
		t.Errorf("Err = %v, want DeadlineExceeded", results[0].Err)
	}
}

func TestRunnerRespectsConcurrencyLimit(t *testing.T) {
	var inFlight, maxFlight atomic.Int32
	makeSlow := func(name string) fakeAnalyzer {
		return fakeAnalyzer{
			name: name,
			run: func(context.Context, Request) (Result, error) {
				n := inFlight.Add(1)
				for {
					old := maxFlight.Load()
					if n <= old || maxFlight.CompareAndSwap(old, n) {
						break
					}
				}
				time.Sleep(80 * time.Millisecond)
				inFlight.Add(-1)
				return Result{Analyzer: name}, nil
			},
		}
	}
	r := NewRunner([]Analyzer{
		makeSlow("a"), makeSlow("b"), makeSlow("c"), makeSlow("d"),
	}, 2, testLog())
	r.Run(context.Background(), goReq())
	if got := maxFlight.Load(); got != 2 {
		t.Fatalf("max in-flight = %d, want 2", got)
	}
}

func TestRunnerRecoversPanickingAnalyzer(t *testing.T) {
	boom := fakeAnalyzer{
		name: "boom",
		run: func(context.Context, Request) (Result, error) {
			panic("kapow")
		},
	}
	r := NewRunner([]Analyzer{boom, okFake("ok")}, 2, testLog())
	results := r.Run(context.Background(), goReq())
	if len(results) != 2 {
		t.Fatalf("len = %d, want 2", len(results))
	}
	if results[0].Analyzer != "boom" {
		t.Fatalf("first = %q, want boom", results[0].Analyzer)
	}
	if results[0].Err == nil {
		t.Fatal("boom.Err = nil, want panic recovered")
	}
	if !strings.Contains(results[0].Err.Error(), "kapow") {
		t.Errorf("boom.Err = %v, want kapow", results[0].Err)
	}
	if results[0].Findings != nil {
		t.Errorf("boom.Findings = %v, want nil", results[0].Findings)
	}
	if results[1].Err != nil || results[1].Analyzer != "ok" {
		t.Errorf("ok result = %+v", results[1])
	}
}

func TestRunnerSkipsUnsupportedLanguages(t *testing.T) {
	clippy := fakeAnalyzer{
		name:  "clippy",
		langs: []model.Language{model.LangRust},
		run: func(context.Context, Request) (Result, error) {
			t.Error("clippy.Run should not be called for a Go-only request")
			return Result{Analyzer: "clippy"}, nil
		},
	}
	govet := fakeAnalyzer{
		name:  "govet",
		langs: []model.Language{model.LangGo},
		run: func(context.Context, Request) (Result, error) {
			return Result{Analyzer: "govet", Findings: []model.Finding{{Title: "ok"}}}, nil
		},
	}
	r := NewRunner([]Analyzer{clippy, govet}, 2, testLog())
	results := r.Run(context.Background(), Request{Files: []string{"a.go"}, Languages: []model.Language{model.LangGo}})
	if len(results) != 2 {
		t.Fatalf("len = %d, want 2", len(results))
	}
	if results[0].Analyzer != "clippy" {
		t.Fatalf("first = %q, want clippy", results[0].Analyzer)
	}
	if !results[0].Skipped {
		t.Error("clippy.Skipped = false, want true")
	}
	if results[0].Err != nil {
		t.Errorf("clippy.Err = %v, want nil", results[0].Err)
	}
	if results[0].Findings != nil {
		t.Errorf("clippy.Findings = %v, want nil", results[0].Findings)
	}
	if results[0].SkipReason == "" {
		t.Error("clippy.SkipReason is empty")
	}
	if results[1].Analyzer != "govet" || results[1].Skipped || results[1].Err != nil {
		t.Errorf("govet result = %+v", results[1])
	}
}

func TestRunnerConcurrencyLessThanOneDoesNotDeadlock(t *testing.T) {
	r := NewRunner([]Analyzer{okFake("a")}, 0, testLog())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan []Result, 1)
	go func() { done <- r.Run(ctx, goReq()) }()
	select {
	case results := <-done:
		if len(results) != 1 || results[0].Analyzer != "a" {
			t.Errorf("results = %+v", results)
		}
	case <-ctx.Done():
		t.Fatal("Run deadlocked with concurrency=0")
	}
}

func TestRunnerSkipsEmptyLanguages(t *testing.T) {
	clippy := fakeAnalyzer{
		name:  "clippy",
		langs: []model.Language{model.LangRust},
		run: func(context.Context, Request) (Result, error) {
			t.Error("clippy.Run must not run when the request has no languages")
			return Result{Analyzer: "clippy"}, nil
		},
	}
	r := NewRunner([]Analyzer{clippy, okFake("unrestricted")}, 2, testLog())
	results := r.Run(context.Background(), Request{Files: []string{"README.md"}})
	if len(results) != 2 {
		t.Fatalf("len = %d, want 2", len(results))
	}
	for _, res := range results {
		if !res.Skipped {
			t.Errorf("%s: Skipped = false, want true", res.Analyzer)
		}
		if res.SkipReason != "no matching language" {
			t.Errorf("%s: SkipReason = %q, want no matching language", res.Analyzer, res.SkipReason)
		}
		if res.Err != nil {
			t.Errorf("%s: Err = %v", res.Analyzer, res.Err)
		}
	}
}

func TestRunnerSkipsEmptyFiles(t *testing.T) {
	r := NewRunner([]Analyzer{okFake("govet")}, 1, testLog())
	results := r.Run(context.Background(), Request{Languages: []model.Language{model.LangGo}})
	if len(results) != 1 {
		t.Fatalf("len = %d, want 1", len(results))
	}
	if !results[0].Skipped || results[0].SkipReason != "no files" {
		t.Errorf("result = %+v, want skipped no files", results[0])
	}
}
