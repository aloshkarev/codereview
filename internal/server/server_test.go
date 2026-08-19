package server

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/store"
)

func tempStoreConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Store.Path = filepath.Join(t.TempDir(), "state.db")
	age := config.Duration(time.Hour)
	cfg.Store.Prune.MaxAge = &age
	return &cfg
}

func openSameStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedPublished(t *testing.T, st *store.Store, project string, iid int) {
	t.Helper()
	f := model.Finding{
		RuleID:      "r",
		Path:        "a.go",
		Line:        1,
		Severity:    model.SeverityInfo,
		Title:       "t",
		Fingerprint: model.ComputeFingerprint("r", "a.go", project),
	}
	err := st.RecordPublished(context.Background(), store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  project,
		MRIID:        iid,
		DiscussionID: "d1",
		NoteID:       1,
		Path:         f.Path,
		Line:         f.Line,
		Severity:     f.Severity,
		HeadSHA:      "h",
		Status:       store.StatusPublished,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustClosed(t *testing.T, st *store.Store, project string, iid int) bool {
	t.Helper()
	closed, err := st.Closed(context.Background(), project, iid)
	if err != nil {
		t.Fatal(err)
	}
	return closed
}

func TestCloseMarksMergeRequestClosed(t *testing.T) {
	appCfg := tempStoreConfig(t)
	st := openSameStore(t, appCfg.Store.Path)
	seedPublished(t, st, "g/p", 8)

	rec := &jobRecorder{}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, appCfg, rec.run, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	resp := postWebhook(s.Handler(), testSecret, mrPayload("close", "g/p", 8, "sha-close"))
	if resp.Code != 200 {
		t.Fatalf("status = %d", resp.Code)
	}
	waitNoJobs(t, rec)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mustClosed(t, st, "g/p", 8) {
			rows, err := st.PublishedFor(context.Background(), "g/p", 8)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("close pruned an MR still inside max_age: %d rows", len(rows))
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("close did not mark the merge request closed")
}

func TestCloseTriggeredPruneDoesNotWaitJobTimeout(t *testing.T) {
	appCfg := tempStoreConfig(t)
	openAge := config.Duration(time.Hour)
	appCfg.Store.Prune.MaxOpenAge = &openAge
	st := openSameStore(t, appCfg.Store.Path)
	for i := 1; i <= 5; i++ {
		seedPublished(t, st, "stale/p", i)
	}
	seedPublished(t, st, "g/p", 8)
	if err := st.MarkOpen(context.Background(), "stale/p", 1); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(appCfg.Store.Path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE merge_requests SET last_seen_at = 1 WHERE project_path = ?`, "stale/p"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	rec := &jobRecorder{}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	const jobTimeout = 3 * time.Second
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     jobTimeout,
		PruneTimeout:   80 * time.Millisecond,
		MRStateLookup: func(ctx context.Context, _ string, _ int) (store.MRState, error) {
			<-ctx.Done()
			return "", ctx.Err()
		},
	}, appCfg, rec.run, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	start := time.Now()
	resp := postWebhook(s.Handler(), testSecret, mrPayload("close", "g/p", 8, "sha-close"))
	if resp.Code != 200 {
		t.Fatalf("status = %d", resp.Code)
	}
	deadline := time.Now().Add(jobTimeout + time.Second)
	seenFlight := false
	for time.Now().Before(deadline) {
		if s.HasInFlightJobs() {
			seenFlight = true
		}
		if seenFlight && !s.HasInFlightJobs() {
			elapsed := time.Since(start)
			if elapsed > 500*time.Millisecond {
				t.Fatalf("close-triggered prune took %v (job_timeout=%v); slow GitLab wedged the worker", elapsed, jobTimeout)
			}
			if !mustClosed(t, st, "g/p", 8) {
				t.Fatal("close did not MarkClosed before prune returned")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("close job still running after %v (seenFlight=%v inFlight=%v)", time.Since(start), seenFlight, s.HasInFlightJobs())
}

func TestMergeMarksMergeRequestClosed(t *testing.T) {
	appCfg := tempStoreConfig(t)
	st := openSameStore(t, appCfg.Store.Path)
	seedPublished(t, st, "g/p", 9)

	rec := &jobRecorder{}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, appCfg, rec.run, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	resp := postWebhook(s.Handler(), testSecret, mrPayload("merge", "g/p", 9, "sha-merge"))
	if resp.Code != 200 {
		t.Fatalf("status = %d", resp.Code)
	}
	waitNoJobs(t, rec)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mustClosed(t, st, "g/p", 9) {
			rows, err := st.PublishedFor(context.Background(), "g/p", 9)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("merge pruned an MR still inside max_age: %d rows", len(rows))
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("merge did not mark the merge request closed")
}

func TestPruneExpiredNeverDeletesOpenMergeRequest(t *testing.T) {
	appCfg := tempStoreConfig(t)
	age := config.Duration(time.Second)
	appCfg.Store.Prune.MaxAge = &age
	st := openSameStore(t, appCfg.Store.Path)
	seedPublished(t, st, "open/p", 1)
	seedPublished(t, st, "closed/p", 2)

	rec := &jobRecorder{}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
		PruneInterval:  200 * time.Millisecond,
	}, appCfg, rec.run, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if postWebhook(s.Handler(), testSecret, mrPayload("close", "closed/p", 2, "sha-c")).Code != 200 {
		t.Fatal("close closed/p")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !mustClosed(t, st, "closed/p", 2) {
		time.Sleep(5 * time.Millisecond)
	}
	if !mustClosed(t, st, "closed/p", 2) {
		t.Fatal("close did not mark closed/p")
	}

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		closedRows, err := st.PublishedFor(context.Background(), "closed/p", 2)
		if err != nil {
			t.Fatal(err)
		}
		openRows, err := st.PublishedFor(context.Background(), "open/p", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(openRows) != 1 {
			t.Fatal("open merge request was pruned")
		}
		if len(closedRows) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("expired closed merge request was not pruned")
}

func TestCloseWaitsForInFlightReviewBeforeMarkClosed(t *testing.T) {
	appCfg := tempStoreConfig(t)
	st := openSameStore(t, appCfg.Store.Path)

	release := make(chan struct{})
	inFlight := make(chan struct{})
	var claimed sync.WaitGroup
	claimed.Add(1)
	runner := func(ctx context.Context, project string, iid int) error {
		_, err := st.DecideAndClaim(ctx, store.DecideInput{
			ProjectPath: project,
			MRIID:       iid,
			HeadSHA:     "head",
			Findings: []model.Finding{{
				RuleID:      "r",
				Path:        "a.go",
				Line:        1,
				Severity:    model.SeverityInfo,
				Title:       "t",
				Fingerprint: model.ComputeFingerprint("r", "a.go", "claim-race"),
			}},
		})
		if err != nil {
			return err
		}
		claimed.Done()
		close(inFlight)
		<-release
		return nil
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, appCfg, runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if postWebhook(s.Handler(), testSecret, mrPayload("open", "g/p", 3, "sha-open")).Code != 200 {
		t.Fatal("open")
	}
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("review never claimed")
	}

	closedCh := make(chan int, 1)
	go func() {
		resp := postWebhook(s.Handler(), testSecret, mrPayload("close", "g/p", 3, "sha-close"))
		closedCh <- resp.Code
	}()
	select {
	case code := <-closedCh:
		if code != 200 {
			t.Fatalf("close status = %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close handler blocked on the in-flight review")
	}
	time.Sleep(50 * time.Millisecond)
	rows, err := st.PublishedFor(context.Background(), "g/p", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != store.StatusClaimed {
		t.Fatalf("claim lost while review in flight: %+v", rows)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		closed, err := st.Closed(context.Background(), "g/p", 3)
		if err != nil {
			t.Fatal(err)
		}
		if closed {
			rows, err := st.PublishedFor(context.Background(), "g/p", 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("prune deleted the claim: %d rows", len(rows))
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("close never marked the MR closed after the review finished")
}

func TestNewRejectsNonPositiveWorkersAndQueue(t *testing.T) {
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	base := Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      1,
		ShutdownGrace:  time.Second,
		JobTimeout:     time.Second,
	}
	cfg := base
	cfg.Workers = 0
	if _, err := New(cfg, disabledStore(t), nopRunner, testLogger()); err == nil {
		t.Fatal("workers 0 accepted")
	}
	cfg = base
	cfg.QueueSize = 0
	if _, err := New(cfg, disabledStore(t), nopRunner, testLogger()); err == nil {
		t.Fatal("queue 0 accepted")
	}
	cfg = base
	cfg.ShutdownGrace = 0
	if _, err := New(cfg, disabledStore(t), nopRunner, testLogger()); err == nil {
		t.Fatal("grace 0 accepted")
	}
	cfg = base
	cfg.Addr = "not-an-address"
	if _, err := New(cfg, disabledStore(t), nopRunner, testLogger()); err == nil {
		t.Fatal("bad addr accepted")
	}
	cfg = base
	cfg.JobTimeout = 0
	if _, err := New(cfg, disabledStore(t), nopRunner, testLogger()); err == nil {
		t.Fatal("job timeout 0 accepted")
	}
}

func nopRunner(context.Context, string, int) error { return nil }

func TestReopenClearsClosedFlag(t *testing.T) {
	appCfg := tempStoreConfig(t)
	st := openSameStore(t, appCfg.Store.Path)
	seedPublished(t, st, "g/p", 4)
	if err := st.MarkClosed(context.Background(), "g/p", 4); err != nil {
		t.Fatal(err)
	}
	rec := &jobRecorder{}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      4,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}, appCfg, rec.run, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if postWebhook(s.Handler(), testSecret, mrPayload("reopen", "g/p", 4, "sha-reopen")).Code != 200 {
		t.Fatal("reopen")
	}
	waitJobs(t, rec, 1)
	if mustClosed(t, st, "g/p", 4) {
		t.Fatal("reopen left the merge request marked closed")
	}
}

func TestShutdownWaitsForInFlightStoreOp(t *testing.T) {
	appCfg := tempStoreConfig(t)
	started := make(chan struct{})
	finished := make(chan struct{})
	var srv *Server
	var opErr error
	runner := func(ctx context.Context, project string, iid int) error {
		close(started)
		time.Sleep(80 * time.Millisecond)
		if srv == nil || srv.store == nil {
			opErr = errStoreClosedUnderJob
			close(finished)
			return opErr
		}
		// Background: the job ctx is cancelled after grace; the probe is
		// whether the store handle is still open.
		opErr = srv.store.MarkOpen(context.Background(), project, iid)
		close(finished)
		return opErr
	}
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      2,
		ShutdownGrace:  40 * time.Millisecond,
		JobTimeout:     2 * time.Second,
	}, appCfg, runner, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	srv = s
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	if postWebhook(s.Handler(), testSecret, mrPayload("open", "g/p", 11, "sha-shut")).Code != 200 {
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
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight job never finished")
	}
	if opErr != nil {
		t.Fatalf("in-flight store op after grace: %v", opErr)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestShutdownAbandonsJobThatIgnoresCancellation(t *testing.T) {
	appCfg := tempStoreConfig(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var srv *Server
	var storeErr error
	runner := func(ctx context.Context, project string, iid int) error {
		close(started)
		<-release // ignores ctx: models a wedged LLM that never returns
		if srv == nil || srv.store == nil {
			storeErr = errStoreClosedUnderJob
			return storeErr
		}
		storeErr = srv.store.MarkOpen(context.Background(), project, iid)
		return storeErr
	}
	var (
		logMu  sync.Mutex
		logBuf bytes.Buffer
	)
	log := slog.New(slog.NewTextHandler(lockedWriter{mu: &logMu, buf: &logBuf}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	s, err := New(Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      2,
		ShutdownGrace:  40 * time.Millisecond,
		JobTimeout:     5 * time.Second,
	}, appCfg, runner, log)
	if err != nil {
		t.Fatal(err)
	}
	srv = s
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	if postWebhook(s.Handler(), testSecret, mrPayload("open", "group/hung", 99, "sha-hang")).Code != 200 {
		t.Fatal("enqueue failed")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job never started")
	}
	cancel()
	start := time.Now()
	select {
	case <-errCh:
	case <-time.After(3 * time.Second):
		t.Fatal("Run hung waiting for a job that ignores cancellation")
	}
	if elapsed := time.Since(start); elapsed > 2*40*time.Millisecond+100*time.Millisecond {
		t.Fatalf("Run took %s, want bounded shutdown (2× grace + 100ms slack)", elapsed)
	}
	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logged, "ignored cancellation") {
		t.Fatalf("log does not name the hang: %s", logged)
	}
	if !strings.Contains(logged, "group/hung") || !strings.Contains(logged, "99") {
		t.Fatalf("log does not name the hung job: %s", logged)
	}
	if s.store == nil {
		t.Fatal("store was closed while a worker still held it")
	}
	if err := s.store.Ping(context.Background()); err != nil {
		t.Fatalf("store ping after abandon: %v", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && s.HasInFlightJobs() {
		time.Sleep(10 * time.Millisecond)
	}
	if storeErr != nil {
		t.Fatalf("job store op after abandon: %v", storeErr)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	t.Logf("abandoned shutdown log: %s", logged)
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

var errStoreClosedUnderJob = errString("server store closed under in-flight job")

type errString string

func (e errString) Error() string { return string(e) }
