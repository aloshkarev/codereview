package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkersBoundConcurrency(t *testing.T) {
	var current, peak atomic.Int64
	block := make(chan struct{})
	started := make(chan struct{}, 8)
	runner := func(ctx context.Context, project string, iid int) error {
		n := current.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-block:
		case <-ctx.Done():
			current.Add(-1)
			return ctx.Err()
		}
		current.Add(-1)
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        2,
		QueueSize:      16,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	h := s.Handler()
	for i := 1; i <= 6; i++ {
		resp := postWebhook(h, testSecret, mrPayload("open", "g/p", i, fmt.Sprintf("sha-%d", i)))
		if resp.Code != 200 && resp.Code != 503 {
			t.Fatalf("status = %d", resp.Code)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && int(peak.Load()) < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	// Wait until two jobs are in flight, then sample peak under load.
	gotStarted := 0
	for gotStarted < 2 {
		select {
		case <-started:
			gotStarted++
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d jobs started", gotStarted)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if peak.Load() > 2 {
		t.Fatalf("peak concurrency = %d, want <= 2", peak.Load())
	}
	close(block)
	for gotStarted < 6 {
		select {
		case <-started:
			gotStarted++
		case <-time.After(3 * time.Second):
			// remaining jobs may have been coalesced per merge request
			goto done
		}
	}
done:
	if peak.Load() > 2 {
		t.Fatalf("peak concurrency = %d, want <= 2", peak.Load())
	}
}

func TestPanickingJobDoesNotKillWorker(t *testing.T) {
	var n atomic.Int64
	runner := func(ctx context.Context, project string, iid int) error {
		n.Add(1)
		if iid == 1 {
			panic("boom")
		}
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      8,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler()
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 1, "sha-panic")).Code != 200 {
		t.Fatal("panic job not accepted")
	}
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 2, "sha-ok")).Code != 200 {
		t.Fatal("follow-up job not accepted")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n.Load() >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("worker did not survive panic: ran %d jobs", n.Load())
}

func TestRunDrainsInFlightThenReturns(t *testing.T) {
	started := make(chan struct{})
	block := make(chan struct{})
	var finished atomic.Bool
	runner := func(ctx context.Context, project string, iid int) error {
		close(started)
		select {
		case <-block:
			finished.Store(true)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	resp := postWebhook(s.Handler(), testSecret, mrPayload("open", "g/p", 1, "sha-drain"))
	if resp.Code != 200 {
		t.Fatalf("status = %d", resp.Code)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job never started")
	}
	cancel()
	select {
	case err := <-errCh:
		t.Fatalf("Run returned before in-flight job finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(block)
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after drain")
	}
	if !finished.Load() {
		t.Fatal("in-flight job was abandoned")
	}
	_ = s.Close()
}

func TestGracePeriodExceededIsReported(t *testing.T) {
	started := make(chan struct{})
	runner := func(ctx context.Context, project string, iid int) error {
		close(started)
		time.Sleep(400 * time.Millisecond)
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	var buf logBuf
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      2,
		ShutdownGrace:  50 * time.Millisecond,
		JobTimeout:     2 * time.Second,
	}, disabledStore(t), runner, buf.logger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	if postWebhook(s.Handler(), testSecret, mrPayload("open", "g/p", 1, "sha-grace")).Code != 200 {
		t.Fatal("enqueue failed")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job never started")
	}
	cancel()
	select {
	case <-errCh:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
	_ = s.Close()
	if !buf.contains("grace") {
		t.Fatalf("exceeded grace period was not logged: %s", buf.String())
	}
}

func TestGoroutineCountReturnsToBaseline(t *testing.T) {
	runner := func(context.Context, string, int) error { return nil }
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        2,
		QueueSize:      64,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	h := s.Handler()
	// Warm workers, then snapshot.
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 1, "warm")).Code != 200 {
		t.Fatal("warm enqueue")
	}
	time.Sleep(100 * time.Millisecond)
	runtime.GC()
	baseline := runtime.NumGoroutine()

	const n = 40
	for i := 0; i < n; i++ {
		resp := postWebhook(h, testSecret, mrPayload("update", "g/p", 100+i, fmt.Sprintf("sha-leak-%d", i)))
		if resp.Code != 200 {
			t.Fatalf("job %d status = %d", i, resp.Code)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("goroutines after %d jobs: %d, baseline %d", n, runtime.NumGoroutine(), baseline)
}

func TestSameMergeRequestCoalescesWhileInFlight(t *testing.T) {
	var runs atomic.Int64
	release := make(chan struct{})
	inFlight := make(chan struct{}, 1)
	runner := func(ctx context.Context, project string, iid int) error {
		runs.Add(1)
		select {
		case inFlight <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        2,
		QueueSize:      8,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler()
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 5, "sha-a")).Code != 200 {
		t.Fatal("first")
	}
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("first job never started")
	}
	// Different SHAs, same MR, while the first is in flight.
	if postWebhook(h, testSecret, mrPayload("update", "g/p", 5, "sha-b")).Code != 200 {
		t.Fatal("second")
	}
	if postWebhook(h, testSecret, mrPayload("update", "g/p", 5, "sha-c")).Code != 200 {
		t.Fatal("third")
	}
	time.Sleep(50 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("concurrent runs = %d, want 1 in-flight", runs.Load())
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		n := runs.Load()
		if n == 2 {
			return
		}
		if n > 2 {
			t.Fatalf("ran %d times, want at most one follow-up after coalesce", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("coalesced follow-up never ran, runs=%d", runs.Load())
}

type logBuf struct {
	mu  sync.Mutex
	buf []byte
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	return len(p), nil
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.buf)
}

func (l *logBuf) contains(sub string) bool {
	return strings.Contains(strings.ToLower(l.String()), strings.ToLower(sub))
}

func (l *logBuf) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelInfo}))
}
