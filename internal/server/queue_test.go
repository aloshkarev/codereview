package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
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
	var done atomic.Int64
	runner := func(ctx context.Context, project string, iid int) error {
		defer done.Add(1)
		if iid%7 == 0 {
			panic("boom")
		}
		if iid%5 == 0 {
			<-ctx.Done()
			return ctx.Err()
		}
		time.Sleep(5 * time.Millisecond)
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        2,
		QueueSize:      64,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     80 * time.Millisecond,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	h := s.Handler()
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 1, "warm")).Code != 200 {
		t.Fatal("warm enqueue")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && done.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	if done.Load() < 1 {
		t.Fatal("warm job never finished")
	}
	runtime.GC()
	baselineG := runtime.NumGoroutine()
	baselineFD := openFDCount(t)

	const n = 40
	for i := 0; i < n; i++ {
		resp := postWebhook(h, testSecret, mrPayload("update", "g/p", 100+i, fmt.Sprintf("sha-leak-%d", i)))
		if resp.Code != 200 {
			t.Fatalf("job %d status = %d", i, resp.Code)
		}
	}
	for i := 0; i < 40; i++ {
		resp := postWebhook(h, "wrong-token", mrPayload("open", "g/p", 1, "sha-401"))
		if resp.Code != 401 {
			t.Fatalf("401 status = %d", resp.Code)
		}
	}
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if done.Load() >= int64(1+n) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if done.Load() < int64(1+n) {
		t.Fatalf("finished %d jobs, want %d", done.Load(), 1+n)
	}
	deadline = time.Now().Add(3 * time.Second)
	var gotG, gotFD int
	for time.Now().Before(deadline) {
		runtime.GC()
		gotG = runtime.NumGoroutine()
		gotFD = openFDCount(t)
		if gotG <= baselineG && gotFD <= baselineFD {
			t.Logf("after %d jobs+panics+timeouts+401s goroutines %d→%d fds %d→%d slots=%d",
				n, baselineG, gotG, baselineFD, gotFD, s.slotCount())
			if s.slotCount() != 0 {
				t.Fatalf("coalesce slots still held: %d", s.slotCount())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("after %d jobs goroutines %d (baseline %d) fds %d (baseline %d) slots %d",
		n, gotG, baselineG, gotFD, baselineFD, s.slotCount())
}

func openFDCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("/proc/self/fd: %v", err)
	}
	return len(entries)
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

func TestCoalescingSlotsAreEvicted(t *testing.T) {
	var done atomic.Int64
	runner := func(context.Context, string, int) error {
		done.Add(1)
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        4,
		QueueSize:      128,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler()
	const n = 80
	for i := 1; i <= n; i++ {
		resp := postWebhook(h, testSecret, mrPayload("open", "g/p", i, fmt.Sprintf("sha-slot-%d", i)))
		if resp.Code != 200 {
			t.Fatalf("job %d status = %d", i, resp.Code)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && done.Load() < n {
		time.Sleep(5 * time.Millisecond)
	}
	if done.Load() < n {
		t.Fatalf("finished %d, want %d", done.Load(), n)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.slotCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("slots = %d after %d distinct merge requests, want 0", s.slotCount(), n)
}

func TestFullQueueDoesNotOrphanPendingFollowUp(t *testing.T) {
	block := make(chan struct{})
	var ran sync.Map
	runner := func(ctx context.Context, project string, iid int) error {
		ran.Store(iid, true)
		if iid == 1 {
			select {
			case <-block:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      1,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, disabledStore(t), runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler()
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 1, "sha-block")).Code != 200 {
		t.Fatal("blocker")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := ran.Load(1); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if postWebhook(h, testSecret, mrPayload("open", "g/p", 2, "sha-queued")).Code != 200 {
		t.Fatal("fill queue")
	}

	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp := postWebhook(h, testSecret, mrPayload("open", "g/p", 99, fmt.Sprintf("sha-a-%d", i)))
			codes <- resp.Code
		}(i)
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != 503 {
			t.Fatalf("follow-up while full queue status = %d, want 503 (must not 200 a job that will be forgotten)", code)
		}
	}
	if _, ok := ran.Load(99); ok {
		t.Fatal("MR 99 ran despite both events returning 503")
	}
	close(block)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := ran.Load(2); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	resp := postWebhook(h, testSecret, mrPayload("open", "g/p", 99, "sha-a-retry"))
	if resp.Code != 200 {
		t.Fatalf("retry after drain status = %d", resp.Code)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := ran.Load(99); ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("MR 99 never ran after the queue drained")
}
