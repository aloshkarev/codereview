package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/version"
)

const testSecret = "webhook-test-secret"

type recordedJob struct {
	Project string
	IID     int
}

type jobRecorder struct {
	mu      sync.Mutex
	jobs    []recordedJob
	block   chan struct{}
	started chan struct{}
}

func (r *jobRecorder) run(ctx context.Context, project string, iid int) error {
	if r.started != nil {
		select {
		case r.started <- struct{}{}:
		default:
		}
	}
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	r.jobs = append(r.jobs, recordedJob{Project: project, IID: iid})
	r.mu.Unlock()
	return nil
}

func (r *jobRecorder) snapshot() []recordedJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedJob, len(r.jobs))
	copy(out, r.jobs)
	return out
}

func waitJobs(t *testing.T, rec *jobRecorder, n int) []recordedJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got := rec.snapshot()
		if len(got) >= n {
			time.Sleep(30 * time.Millisecond)
			got = rec.snapshot()
			if len(got) != n {
				t.Fatalf("got %d jobs, want %d: %+v", len(got), n, got)
			}
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %d jobs, got %d: %+v", n, len(rec.snapshot()), rec.snapshot())
	return nil
}

func waitNoJobs(t *testing.T, rec *jobRecorder) {
	t.Helper()
	time.Sleep(80 * time.Millisecond)
	got := rec.snapshot()
	if len(got) != 0 {
		t.Fatalf("enqueued %d jobs, want 0: %+v", len(got), got)
	}
}

func disabledStore(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	off := false
	cfg.Store.Enabled = &off
	cfg.Store.Path = ""
	return &cfg
}

func testLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func newTestServer(t *testing.T, rec *jobRecorder, workers, queue int) *Server {
	t.Helper()
	t.Setenv("CREV_WEBHOOK_SECRET", testSecret)
	if rec == nil {
		rec = &jobRecorder{}
	}
	cfg := Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        workers,
		QueueSize:      queue,
		ShutdownGrace:  2 * time.Second,
		JobTimeout:     5 * time.Second,
	}
	s, err := New(cfg, disabledStore(t), rec.run, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func mrPayload(action, project string, iid int, sha string) []byte {
	if sha == "" {
		sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	}
	return []byte(fmt.Sprintf(`{
  "object_kind": "merge_request",
  "project": {"path_with_namespace": %q},
  "object_attributes": {
    "iid": %d,
    "action": %q,
    "last_commit": {"id": %q}
  }
}`, project, iid, action, sha))
}

func postWebhook(h http.Handler, token string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Gitlab-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOpenEnqueuesProjectAndIID(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	resp := postWebhook(s.Handler(), testSecret, mrPayload("open", "group/proj", 7, "sha-open"))
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", resp.Code, resp.Body.Bytes())
	}
	jobs := waitJobs(t, rec, 1)
	if jobs[0].Project != "group/proj" || jobs[0].IID != 7 {
		t.Fatalf("job = %+v, want group/proj!7", jobs[0])
	}
}

func TestUpdateAndReopenEnqueue(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	h := s.Handler()
	for i, action := range []string{"update", "reopen"} {
		sha := fmt.Sprintf("sha-%s", action)
		resp := postWebhook(h, testSecret, mrPayload(action, "g/p", 10+i, sha))
		if resp.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", action, resp.Code)
		}
	}
	jobs := waitJobs(t, rec, 2)
	got := map[string]int{}
	for _, j := range jobs {
		got[fmt.Sprintf("%s!%d", j.Project, j.IID)]++
	}
	if got["g/p!10"] != 1 || got["g/p!11"] != 1 {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestCloseMergeApprovedDoNotEnqueue(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	h := s.Handler()
	for _, action := range []string{"close", "merge", "approved"} {
		resp := postWebhook(h, testSecret, mrPayload(action, "g/p", 3, "sha-"+action))
		if resp.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", action, resp.Code)
		}
	}
	waitNoJobs(t, rec)
}

func TestMissingTokenReturns401AndEnqueuesNothing(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	resp := postWebhook(s.Handler(), "", mrPayload("open", "g/p", 1, "sha"))
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.Code)
	}
	waitNoJobs(t, rec)
}

func TestWrongTokenReturns401AndEnqueuesNothing(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	resp := postWebhook(s.Handler(), "wrong-token", mrPayload("open", "g/p", 1, "sha"))
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.Code)
	}
	waitNoJobs(t, rec)
}

func TestTokenCompareIsConstantTimeOverRawBytes(t *testing.T) {
	if tokenEqual([]byte(testSecret), []byte(testSecret)) != true {
		t.Fatal("equal tokens must match")
	}
	if tokenEqual([]byte("abc"), []byte("abd")) {
		t.Fatal("different tokens must not match")
	}
	if tokenEqual([]byte("ab"), []byte("abc")) {
		t.Fatal("length mismatch must not match")
	}
	if tokenEqual(nil, []byte(testSecret)) {
		t.Fatal("nil token must not match")
	}
	src, err := os.ReadFile("webhook.go")
	if err != nil {
		t.Fatalf("read webhook.go: %v", err)
	}
	text := string(src)
	if !strings.Contains(text, "subtle.ConstantTimeCompare") {
		t.Fatal("token comparison must use crypto/subtle.ConstantTimeCompare")
	}
	if !strings.Contains(text, "sha256.Sum256") {
		t.Fatal("token comparison must hash both sides so the compare is on equal-length digests")
	}
	if strings.Contains(text, "got == want") || strings.Contains(text, "token == secret") {
		t.Fatal("token comparison must not use naive ==")
	}
	_ = subtle.ConstantTimeCompare
}

func TestWrongLengthTokenReturns401AndEnqueuesNothing(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	h := s.Handler()
	prefix := testSecret[:len(testSecret)-1]
	suffix := testSecret + "x"
	for _, tok := range []string{prefix, suffix} {
		resp := postWebhook(h, tok, mrPayload("open", "g/p", 1, "sha-len"))
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: status = %d, want 401", tok, resp.Code)
		}
	}
	waitNoJobs(t, rec)
}

func TestNonJSONBodyReturns400(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	resp := postWebhook(s.Handler(), testSecret, []byte("not-json"))
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.Code)
	}
	if strings.Contains(resp.Body.String(), "not-json") {
		t.Fatal("response echoed the body")
	}
	waitNoJobs(t, rec)
}

func TestUnknownObjectKindReturns200AndEnqueuesNothing(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	body := []byte(`{"object_kind":"push","project":{"path_with_namespace":"g/p"}}`)
	resp := postWebhook(s.Handler(), testSecret, body)
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Code)
	}
	waitNoJobs(t, rec)
}

func TestDuplicateEventWithinDedupWindowEnqueuedOnce(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 8)
	h := s.Handler()
	body := mrPayload("update", "g/p", 4, "same-sha")
	for i := 0; i < 3; i++ {
		resp := postWebhook(h, testSecret, body)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d", resp.Code)
		}
	}
	waitJobs(t, rec, 1)
}

func TestFullQueueReturns503(t *testing.T) {
	block := make(chan struct{})
	rec := &jobRecorder{block: block}
	s := newTestServer(t, rec, 1, 1)
	h := s.Handler()
	first := postWebhook(h, testSecret, mrPayload("open", "g/p", 1, "sha-1"))
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d", first.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	iid := 2
	for time.Now().Before(deadline) {
		second := postWebhook(h, testSecret, mrPayload("open", "g/p", iid, fmt.Sprintf("sha-%d", iid)))
		iid++
		if second.Code == http.StatusServiceUnavailable {
			close(block)
			return
		}
		if second.Code != http.StatusOK {
			t.Fatalf("second status = %d", second.Code)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(block)
	t.Fatal("expected 503 once the single worker and queue slot were occupied")
}

func TestHealthzReturnsVersionJSON(t *testing.T) {
	s := newTestServer(t, &jobRecorder{}, 1, 1)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("json: %v body %s", err, rr.Body.Bytes())
	}
	if body["version"] == "" {
		t.Fatalf("missing version: %s", rr.Body.Bytes())
	}
	if !strings.Contains(body["version"], version.Version) && body["version"] != version.String() {
		t.Fatalf("version %q does not name %q", body["version"], version.Version)
	}
}

func TestHandlerReturnsBeforeReviewRuns(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	rec := &jobRecorder{block: block, started: started}
	s := newTestServer(t, rec, 1, 4)
	done := make(chan int, 1)
	go func() {
		resp := postWebhook(s.Handler(), testSecret, mrPayload("open", "g/p", 9, "sha-block"))
		done <- resp.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("status = %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler blocked on the runner")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("runner never started")
	}
	if n := len(rec.snapshot()); n != 0 {
		t.Fatalf("runner finished before unblock: %d jobs", n)
	}
	close(block)
	waitJobs(t, rec, 1)
}

func TestOversizedBodyRejected(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	body := bytes.Repeat([]byte("x"), maxBodyBytes+1)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitlab-Token", testSecret)
	req.ContentLength = int64(len(body))
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge && rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 413 or 400", rr.Code)
	}
	if strings.Contains(rr.Body.String(), strings.Repeat("x", 32)) {
		t.Fatal("response echoed the oversized body")
	}
	waitNoJobs(t, rec)
}

func TestHostileProjectPathRejected(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	h := s.Handler()
	paths := []string{
		"../etc/passwd",
		"group/../../../etc",
		"http://evil.example/x",
		strings.Repeat("a", 300) + "/proj",
		"group\\proj",
		"/leading/slash",
		"",
	}
	for _, p := range paths {
		resp := postWebhook(h, testSecret, mrPayload("open", p, 1, "sha-"+p[:min(8, len(p))]))
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("path %q: status = %d, want 400", p, resp.Code)
		}
	}
	waitNoJobs(t, rec)
}

func TestZeroAndNegativeIIDRejected(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	h := s.Handler()
	for _, iid := range []int{0, -1, -99} {
		resp := postWebhook(h, testSecret, mrPayload("open", "g/p", iid, fmt.Sprintf("sha-%d", iid)))
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("iid %d: status = %d, want 400", iid, resp.Code)
		}
	}
	waitNoJobs(t, rec)
}

func TestEmptySecretIsStartupError(t *testing.T) {
	t.Setenv("CREV_WEBHOOK_SECRET", "")
	cfg := Config{
		Addr:           "127.0.0.1:0",
		SecretTokenEnv: "CREV_WEBHOOK_SECRET",
		Workers:        1,
		QueueSize:      1,
		ShutdownGrace:  time.Second,
		JobTimeout:     time.Second,
	}
	_, err := New(cfg, disabledStore(t), func(context.Context, string, int) error { return nil }, testLogger())
	if err == nil {
		t.Fatal("expected startup error for empty secret")
	}
	if !strings.Contains(err.Error(), "secret") && !strings.Contains(err.Error(), "CREV_WEBHOOK_SECRET") {
		t.Fatalf("error %q does not mention the secret", err)
	}
}

func Test401DoesNotParseBody(t *testing.T) {
	var reads atomic.Int64
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	body := mrPayload("open", "g/p", 1, "sha")
	req := httptest.NewRequest(http.MethodPost, "/webhook", &countingReader{r: bytes.NewReader(body), n: &reads})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitlab-Token", "nope")
	req.ContentLength = int64(len(body))
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rr.Code)
	}
	if reads.Load() != 0 {
		t.Fatalf("401 path read %d body bytes", reads.Load())
	}
	waitNoJobs(t, rec)
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func TestPostRootIsNotAWebhook(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(mrPayload("open", "g/p", 1, "sha-root")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitlab-Token", testSecret)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("POST / status = %d, want 404", rr.Code)
	}
	waitNoJobs(t, rec)
}

func TestDuplicateIIDKeysRejected(t *testing.T) {
	rec := &jobRecorder{}
	s := newTestServer(t, rec, 1, 4)
	body := []byte(`{"object_kind":"merge_request","project":{"path_with_namespace":"g/p"},"object_attributes":{"iid":0,"iid":7,"action":"open","last_commit":{"id":"deadbeef"}}}`)
	resp := postWebhook(s.Handler(), testSecret, body)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.Code)
	}
	if strings.Contains(resp.Body.String(), "deadbeef") || strings.Contains(resp.Body.String(), "iid") {
		t.Fatalf("response echoed payload: %s", resp.Body.String())
	}
	waitNoJobs(t, rec)
}
