package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
)

const testAPIKey = "sk-test-secret-key-do-not-leak"

type sampleOut struct {
	Title      string  `json:"title"`
	Confidence float64 `json:"confidence"`
}

func sampleOutSchema() *Schema {
	s := sampleSchema()
	return &s
}

func completionJSON(content string, usage map[string]int) []byte {
	body := map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion",
		"model":   "test-model",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
	}
	if usage != nil {
		body["usage"] = usage
	}
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return raw
}

func emptyChoicesJSON() []byte {
	raw, err := json.Marshal(map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion",
		"model":   "test-model",
		"choices": []any{},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func testLog(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func testLLMConfig(baseURL string) config.LLM {
	seed := 1
	return config.LLM{
		BaseURL:          baseURL,
		Timeout:          config.Duration(5 * time.Second),
		StructuredOutput: config.StructuredOutputJSONSchema,
		MaxRetries:       2,
		DefaultRole:      "review",
		Roles: map[string]config.RoleConfig{
			"review": {
				Model:       "review-model",
				Temperature: 0,
				MaxTokens:   256,
				Seed:        &seed,
			},
			"triage": {
				Model:       "triage-model",
				Temperature: 0,
				MaxTokens:   128,
				Seed:        &seed,
			},
		},
	}
}

func newTestClient(t *testing.T, cfg config.LLM, key string, log *slog.Logger, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg.BaseURL = srv.URL + "/v1"
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	c, err := NewOpenAIWithHTTP(cfg, key, log, srv.Client())
	if err != nil {
		t.Fatalf("NewOpenAIWithHTTP: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	c.jitter = func(_ int, base time.Duration) time.Duration { return base }
	c.sleep = func(ctx context.Context, d time.Duration) error {
		if d <= 0 {
			return nil
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
	return c, srv
}

func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	defer r.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	return body
}

func TestTier1TypedSuccess(t *testing.T) {
	var logBuf bytes.Buffer
	var gotBody map[string]any
	c, _ := newTestClient(t, testLLMConfig(""), testAPIKey, testLog(&logBuf), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testAPIKey {
			t.Errorf("Authorization = %q", got)
		}
		gotBody = decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"use after free","confidence":0.9}`, map[string]int{
			"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18,
		}))
	})
	req := Request{Role: "review", System: "sys", User: "look at this", Schema: sampleOutSchema()}
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, req)
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "use after free" {
		t.Errorf("Title = %q", got.Title)
	}
	if got.Confidence != 0.9 {
		t.Errorf("Confidence = %v", got.Confidence)
	}
	if resp.Tier != TierJSONSchema {
		t.Errorf("Tier = %v, want TierJSONSchema", resp.Tier)
	}
	if c.Usage().CompletionsByTier[TierJSONSchema] != 1 {
		t.Errorf("CompletionsByTier[json_schema] = %d, want 1", c.Usage().CompletionsByTier[TierJSONSchema])
	}
	if resp.Model != "test-model" {
		t.Errorf("Model = %q", resp.Model)
	}
	if !resp.Usage.Present {
		t.Fatal("Usage.Present = false")
	}
	if resp.Usage.PromptTokens != 11 || resp.Usage.CompletionTokens != 7 || resp.Usage.TotalTokens != 18 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	rf, _ := gotBody["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Errorf("response_format.type = %#v", rf["type"])
	}
	js, _ := rf["json_schema"].(map[string]any)
	if js["name"] != "sample_finding" {
		t.Errorf("json_schema.name = %#v", js["name"])
	}
	if js["strict"] != true {
		t.Errorf("json_schema.strict = %#v, want true", js["strict"])
	}
	if _, ok := js["schema"]; !ok {
		t.Fatal("json_schema.schema missing")
	}
	if gotBody["model"] != "review-model" {
		t.Errorf("model = %#v", gotBody["model"])
	}
	if gotBody["temperature"] != float64(0) {
		t.Errorf("temperature = %#v", gotBody["temperature"])
	}
	if gotBody["seed"] != float64(1) {
		t.Errorf("seed = %#v, want 1", gotBody["seed"])
	}
	if gotBody["stream"] != false {
		t.Errorf("stream = %#v", gotBody["stream"])
	}
	if _, ok := gotBody["structured_outputs"]; ok {
		t.Error("tier 1 must not send structured_outputs")
	}
}

func TestTier2AfterResponseFormatRejected(t *testing.T) {
	var n atomic.Int32
	var bodies []map[string]any
	var mu sync.Mutex
	c, _ := newTestClient(t, testLLMConfig(""), testAPIKey, nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		i := n.Add(1)
		if _, ok := body["response_format"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown parameter: response_format"}}`))
			return
		}
		if i < 1 {
			t.Error("unexpected call")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"from-tier-2","confidence":0.4}`, map[string]int{
			"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5,
		}))
	})
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "from-tier-2" {
		t.Errorf("Title = %q", got.Title)
	}
	if resp.Tier != TierVLLMStructured {
		t.Errorf("Tier = %v, want TierVLLMStructured", resp.Tier)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("calls = %d, want 2 (tier1 fail + tier2 ok)", len(bodies))
	}
	if _, ok := bodies[0]["response_format"]; !ok {
		t.Fatal("first request missing response_format")
	}
	so, ok := bodies[1]["structured_outputs"].(map[string]any)
	if !ok {
		t.Fatalf("second request structured_outputs = %#v", bodies[1]["structured_outputs"])
	}
	if _, ok := so["json"]; !ok {
		t.Errorf("structured_outputs.json missing: %#v", so)
	}
	if _, ok := bodies[1]["response_format"]; ok {
		t.Error("tier 2 must not send response_format")
	}
}

func TestTier3ExtractsFencedAndProse(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "fenced", content: "```json\n{\"title\":\"fenced\",\"confidence\":0.2}\n```"},
		{name: "prose", content: "Sure. {\"title\":\"prose\",\"confidence\":0.3} hope that helps."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testLLMConfig("")
			cfg.StructuredOutput = config.StructuredOutputNone
			c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
				body := decodeBody(t, r)
				if _, ok := body["response_format"]; ok {
					t.Error("mode none must not send response_format")
				}
				if _, ok := body["structured_outputs"]; ok {
					t.Error("mode none must not send structured_outputs")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(completionJSON(tt.content, nil))
			})
			got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
				Role: "review", User: "u", Schema: sampleOutSchema(),
			})
			if err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			if resp.Tier != TierExtract {
				t.Errorf("Tier = %v, want TierExtract", resp.Tier)
			}
			if tt.name == "fenced" && got.Title != "fenced" {
				t.Errorf("Title = %q", got.Title)
			}
			if tt.name == "prose" && got.Title != "prose" {
				t.Errorf("Title = %q", got.Title)
			}
		})
	}
}

func TestTier3FallbackAfterBothConstrainedTiersRejected(t *testing.T) {
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		if _, ok := body["response_format"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"response_format not supported"}}`))
			return
		}
		if _, ok := body["structured_outputs"]; ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"message":"structured_outputs unknown"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON("answer:\n{\"title\":\"extracted\",\"confidence\":1}", nil))
	})
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "extracted" {
		t.Errorf("Title = %q", got.Title)
	}
	if resp.Tier != TierExtract {
		t.Errorf("Tier = %v", resp.Tier)
	}
	if got := c.Usage().CompletionsByTier[TierExtract]; got != 1 {
		t.Errorf("CompletionsByTier[extract] = %d, want 1", got)
	}
}

func TestTier3BracesInsideStringLiterals(t *testing.T) {
	content := `note {"title":"a}b{c","confidence":0.1}`
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(content, nil))
	})
	got, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "a}b{c" {
		t.Errorf("Title = %q, want braces preserved from string literals", got.Title)
	}
}

func TestSchemaViolationIsTypedError(t *testing.T) {
	retries := 0
	cfg := testLLMConfig("")
	zero := 0
	cfg.SchemaRetries = &zero
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		retries++
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"only"}`, nil))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected schema error")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
	if retries != 1 {
		t.Errorf("HTTP calls = %d, want 1 when schema_retries is 0 extra", retries)
	}
}

func TestSchemaViolationRetriesOnce(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		i := n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if i == 1 {
			_, _ = w.Write(completionJSON(`{"title":"only"}`, nil))
			return
		}
		msgs, _ := body["messages"].([]any)
		raw, _ := json.Marshal(msgs)
		if !bytes.Contains(raw, []byte("schema")) && !bytes.Contains(bytes.ToLower(raw), []byte("json")) {
			t.Errorf("corrective retry messages = %s, want a schema/json instruction", raw)
		}
		_, _ = w.Write(completionJSON(`{"title":"fixed","confidence":0.8}`, nil))
	})
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "fixed" {
		t.Errorf("Title = %q", got.Title)
	}
	if n.Load() != 2 {
		t.Errorf("calls = %d, want 2", n.Load())
	}
	if resp.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", resp.Attempts)
	}
}

func TestTruncatedJSON(t *testing.T) {
	zero := 0
	cfg := testLLMConfig("")
	cfg.SchemaRetries = &zero
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"cut","confidence":`, nil))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected error for truncated JSON")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
}

func TestEmptyChoices(t *testing.T) {
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(emptyChoicesJSON())
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	var ne *NoChoicesError
	if !errors.As(err, &ne) {
		t.Fatalf("err %T %v, want *NoChoicesError", err, err)
	}
	if c.Usage().UnknownCalls != 0 {
		t.Errorf("UnknownCalls = %d, want 0 (failed call is not accounted)", c.Usage().UnknownCalls)
	}
}

func TestRetry429WithRetryAfter(t *testing.T) {
	var n atomic.Int32
	var slept []time.Duration
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"slow down"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, map[string]int{
			"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2,
		}))
	})
	c.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if n.Load() != 2 {
		t.Errorf("calls = %d, want 2", n.Load())
	}
	if len(slept) != 1 || slept[0] != 2*time.Second {
		t.Errorf("sleeps = %v, want [2s] from Retry-After", slept)
	}
}

func TestRetry429WithoutRetryAfterUsesBackoff(t *testing.T) {
	backoff := config.Duration(400 * time.Millisecond)
	cfg := testLLMConfig("")
	cfg.InitialBackoff = &backoff
	var slept []time.Duration
	var n atomic.Int32
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "retry")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	c.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if len(slept) != 1 || slept[0] != 400*time.Millisecond {
		t.Errorf("sleeps = %v, want [400ms]", slept)
	}
}

func TestRetry500ThenSuccess(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "boom")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"recovered","confidence":0.5}`, nil))
	})
	c.sleep = func(context.Context, time.Duration) error { return nil }
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "recovered" {
		t.Errorf("Title = %q", got.Title)
	}
	if n.Load() != 2 {
		t.Errorf("calls = %d, want 2", n.Load())
	}
	if resp.Attempts < 2 {
		t.Errorf("Attempts = %d, want at least 2", resp.Attempts)
	}
}

func Test400IsNotRetried(t *testing.T) {
	var n atomic.Int32
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	c, _ := newTestClient(t, cfg, testAPIKey, nil, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		decodeBody(t, r)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request about the prompt"}}`))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected HTTP error")
	}
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("err %T %v, want *HTTPError", err, err)
	}
	if he.StatusCode != 400 {
		t.Errorf("StatusCode = %d", he.StatusCode)
	}
	if n.Load() != 1 {
		t.Errorf("calls = %d, want 1 (no retry, no tier fallback on none)", n.Load())
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Errorf("error leaked API key: %v", err)
	}
	if c.Usage().UnknownCalls != 0 {
		t.Errorf("UnknownCalls = %d, want 0 (failed HTTP is not accounted)", c.Usage().UnknownCalls)
	}
}

func TestContextCanceledMidFlight(t *testing.T) {
	started := make(chan struct{})
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		close(started)
		<-r.Context().Done()
		// Returning without a body lets net/http complete an empty 200.
		// roundTrip must still surface context.Canceled: the caller cancelled.
	})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, _, err := CompleteJSON[sampleOut](ctx, c, Request{
			Role: "review", User: "u", Schema: sampleOutSchema(),
		})
		errCh <- err
	}()
	<-started
	cancel()
	err := <-errCh
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestRetryCutShortByCallerDeadline(t *testing.T) {
	backoff := config.Duration(time.Hour)
	cfg := testLLMConfig("")
	cfg.InitialBackoff = &backoff
	cfg.MaxRetries = 5
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "nope")
	})
	var slept []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		slept = append(slept, d)
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := CompleteJSON[sampleOut](ctx, c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected deadline error")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want deadline", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("elapsed %s; retry must not sleep the 1h backoff past the deadline", elapsed)
	}
	for _, d := range slept {
		if d >= time.Hour {
			t.Errorf("slept %s, must cut short of 1h backoff", d)
		}
	}
}

func TestTokenAccountingWithAndWithoutUsage(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		if n.Add(1) == 1 {
			_, _ = w.Write(completionJSON(`{"title":"a","confidence":1}`, map[string]int{
				"prompt_tokens": 10, "completion_tokens": 4, "total_tokens": 14,
			}))
			return
		}
		_, _ = w.Write(completionJSON(`{"title":"b","confidence":1}`, nil))
	})
	req := Request{Role: "review", User: "u", Schema: sampleOutSchema()}
	_, resp1, err := CompleteJSON[sampleOut](context.Background(), c, req)
	if err != nil {
		t.Fatalf("call 1: %v", err)
	}
	if !resp1.Usage.Present || resp1.Usage.PromptTokens != 10 || resp1.Usage.CompletionTokens != 4 || resp1.Usage.TotalTokens != 14 {
		t.Errorf("call 1 usage = %+v", resp1.Usage)
	}
	_, resp2, err := CompleteJSON[sampleOut](context.Background(), c, req)
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	if resp2.Usage.Present {
		t.Errorf("call 2 Present = true; usage was absent")
	}
	if resp2.Usage.PromptTokens != 0 || resp2.Usage.CompletionTokens != 0 || resp2.Usage.TotalTokens != 0 {
		t.Errorf("call 2 invented counts: %+v", resp2.Usage)
	}
	sum := c.Usage()
	if sum.PromptTokens != 10 || sum.CompletionTokens != 4 || sum.TotalTokens != 14 {
		t.Errorf("aggregate = %+v, want known-only 10/4/14", sum)
	}
	if sum.UnknownCalls != 1 {
		t.Errorf("UnknownCalls = %d, want 1", sum.UnknownCalls)
	}
	if sum.CompletionsByTier[TierJSONSchema] != 2 {
		t.Errorf("CompletionsByTier[json_schema] = %d, want 2", sum.CompletionsByTier[TierJSONSchema])
	}
}

func TestTierMemoSkipsKnownFailedTier(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		if _, ok := body["response_format"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"response_format unknown"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	req := Request{Role: "review", User: "u", Schema: sampleOutSchema()}
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, req); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, req); err != nil {
		t.Fatalf("second: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("calls = %d, want 3 (tier1+tier2, then memoised tier2)", len(bodies))
	}
	if _, ok := bodies[2]["response_format"]; ok {
		t.Fatal("third request re-attempted failed tier 1")
	}
	if _, ok := bodies[2]["structured_outputs"]; !ok {
		t.Fatal("third request missing structured_outputs")
	}
}

func TestUnmappedRoleFallsBackToDefault(t *testing.T) {
	var gotModel any
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		gotModel = body["model"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "architecture", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if gotModel != "review-model" {
		t.Errorf("model = %#v, want review-model (default_role fallback)", gotModel)
	}
}

func TestBearerOmittedWhenNoAPIKey(t *testing.T) {
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want empty", got)
		}
		decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
}

func TestAPIKeyAbsentFromLogsErrorsAndDump(t *testing.T) {
	var logBuf bytes.Buffer
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	c, _ := newTestClient(t, cfg, testAPIKey, testLog(&logBuf), func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"nope ` + testAPIKey + `"}}`))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", System: "sys " + testAPIKey, User: "user " + testAPIKey, Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Errorf("error leaked key: %v", err)
	}
	if strings.Contains(logBuf.String(), testAPIKey) {
		t.Errorf("log leaked key: %s", logBuf.String())
	}
	dump := c.LastRequestDump()
	if strings.Contains(dump, testAPIKey) {
		t.Errorf("request dump leaked key: %s", dump)
	}
	if dump == "" {
		t.Error("LastRequestDump empty; debug dump must exist and be redacted")
	}
}

func TestOutboundSchemaAdditionalPropertiesFalse(t *testing.T) {
	var schema any
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		rf := body["response_format"].(map[string]any)
		js := rf["json_schema"].(map[string]any)
		schema = js["schema"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"additionalProperties":false`)) && !bytes.Contains(raw, []byte(`"additionalProperties": false`)) {
		t.Errorf("outbound schema missing additionalProperties:false: %s", raw)
	}
}

func TestCloseIdempotent(t *testing.T) {
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestConcurrentCompleteRace(t *testing.T) {
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, map[string]int{
			"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2,
		}))
	})
	const n = 16
	var wg sync.WaitGroup
	wg.Add(n)
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
				Role: "review", User: "u", Schema: sampleOutSchema(),
			})
			errCh <- err
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("CompleteJSON: %v", err)
		}
	}
	sum := c.Usage()
	if sum.PromptTokens != n || sum.CompletionTokens != n || sum.TotalTokens != 2*n {
		t.Errorf("aggregate = %+v, want %d/%d/%d", sum, n, n, 2*n)
	}
	if sum.CompletionsByTier[TierJSONSchema] != n {
		t.Errorf("CompletionsByTier[json_schema] = %d, want %d", sum.CompletionsByTier[TierJSONSchema], n)
	}
}

func TestFakeRecordsAndReturnsByRole(t *testing.T) {
	f := NewFake(map[string]string{"review": `{"title":"fake","confidence":1}`})
	resp, err := f.Complete(context.Background(), Request{Role: "review", User: "u"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Text != `{"title":"fake","confidence":1}` {
		t.Errorf("Text = %s", resp.Text)
	}
	if len(f.Requests) != 1 || f.Requests[0].Role != "review" {
		t.Errorf("Requests = %#v", f.Requests)
	}
}

func TestHTTPErrorExcerptIsCappedAndRedacted(t *testing.T) {
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	c, _ := newTestClient(t, cfg, testAPIKey, nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("prefix " + testAPIKey + " "))
		_, _ = w.Write(bytes.Repeat([]byte("x"), 20_000))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if strings.Contains(msg, testAPIKey) {
		t.Error("error excerpt leaked API key")
	}
	if len(msg) > 12_000 {
		t.Errorf("error length %d, excerpt must be capped", len(msg))
	}
}

func TestRoleSelectsSamplingParams(t *testing.T) {
	seed := 9
	topP := 0.5
	cfg := testLLMConfig("")
	cfg.Roles["triage"] = config.RoleConfig{
		Model: "triage-model", Temperature: 0, MaxTokens: 64, Seed: &seed, TopP: &topP,
	}
	var body map[string]any
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		body = decodeBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "triage", User: "u", Schema: sampleOutSchema(),
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if body["model"] != "triage-model" {
		t.Errorf("model = %#v", body["model"])
	}
	if body["max_tokens"] != float64(64) {
		t.Errorf("max_tokens = %#v", body["max_tokens"])
	}
	if body["seed"] != float64(9) {
		t.Errorf("seed = %#v", body["seed"])
	}
	if body["top_p"] != 0.5 {
		t.Errorf("top_p = %#v", body["top_p"])
	}
}

func TestRetry429WithRetryAfterHTTPDate(t *testing.T) {
	var n atomic.Int32
	var slept []time.Duration
	c, _ := newTestClient(t, testLLMConfig(""), "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		if n.Add(1) == 1 {
			when := time.Now().Add(3 * time.Second).UTC()
			w.Header().Set("Retry-After", when.Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"slow down"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"ok","confidence":1}`, nil))
	})
	c.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	if _, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if n.Load() != 2 {
		t.Errorf("calls = %d, want 2", n.Load())
	}
	if len(slept) != 1 {
		t.Fatalf("sleeps = %v, want one Retry-After delay", slept)
	}
	if slept[0] < 2*time.Second || slept[0] > 4*time.Second {
		t.Errorf("sleep = %s, want ~3s from HTTP-date Retry-After", slept[0])
	}
}

func TestClassifyConstrainedHTTPError(t *testing.T) {
	tests := []struct {
		body string
		want constrainedErrorKind
	}{
		{`{"error":{"message":"Unknown parameter: response_format"}}`, constrainedUnsupportedField},
		{`{"error":{"message":"Unknown parameter: json_schema"}}`, constrainedUnsupportedField},
		{`{"error":{"message":"response_format not supported"}}`, constrainedUnsupportedField},
		{`{"error":{"message":"structured_outputs unknown"}}`, constrainedUnsupportedField},
		{`{"error":{"message":"response_format unknown"}}`, constrainedUnsupportedField},
		{`Invalid schema: unknown keyword $typo`, constrainedSchemaProblem},
		{`jsonschema: $ref not found`, constrainedSchemaProblem},
		{`$defs missing`, constrainedSchemaProblem},
		{`failed to compile guided json`, constrainedSchemaProblem},
		{``, constrainedSchemaProblem},
		{`bad request`, constrainedSchemaProblem},
	}
	for _, tt := range tests {
		if got := classifyConstrainedHTTPError(tt.body); got != tt.want {
			t.Errorf("classify(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
}

func TestUnknownParameter400FallsThroughAndLogsExcerpt(t *testing.T) {
	var logBuf bytes.Buffer
	var n atomic.Int32
	c, _ := newTestClient(t, testLLMConfig(""), testAPIKey, testLog(&logBuf), func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		i := n.Add(1)
		if _, ok := body["response_format"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown parameter: response_format key=` + testAPIKey + `"}}`))
			return
		}
		if i < 1 {
			t.Error("unexpected call")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(completionJSON(`{"title":"from-tier-2","confidence":0.4}`, nil))
	})
	got, resp, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if got.Title != "from-tier-2" {
		t.Errorf("Title = %q", got.Title)
	}
	if resp.Tier != TierVLLMStructured {
		t.Errorf("Tier = %v, want TierVLLMStructured", resp.Tier)
	}
	if n.Load() != 2 {
		t.Errorf("calls = %d, want 2 (tier1 unsupported + tier2 ok)", n.Load())
	}
	logs := logBuf.String()
	if strings.Contains(logs, testAPIKey) {
		t.Errorf("log leaked API key: %s", logs)
	}
	if !strings.Contains(logs, "llm structured-output tier failed; will not retry this tier") {
		t.Errorf("missing tier-failed Info log: %s", logs)
	}
	if !strings.Contains(logs, "tier=json_schema") {
		t.Errorf("missing tier=json_schema in logs: %s", logs)
	}
	if !strings.Contains(logs, "status=400") {
		t.Errorf("missing status=400 in logs: %s", logs)
	}
	if !strings.Contains(logs, "Unknown parameter") {
		t.Errorf("missing body excerpt in logs: %s", logs)
	}
	if !strings.Contains(logs, "[redacted]") {
		t.Errorf("excerpt must redact the API key: %s", logs)
	}
}

func TestSchemaCompilation400DoesNotFallThrough(t *testing.T) {
	var logBuf bytes.Buffer
	var n atomic.Int32
	var bodies []map[string]any
	var mu sync.Mutex
	c, _ := newTestClient(t, testLLMConfig(""), testAPIKey, testLog(&logBuf), func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		n.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema: unknown keyword $typo key=` + testAPIKey + `"}}`))
	})
	req := Request{Role: "review", User: "u", Schema: sampleOutSchema()}
	got, _, err := CompleteJSON[sampleOut](context.Background(), c, req)
	if err == nil {
		t.Fatal("expected HTTP error for schema compilation 400")
	}
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("err %T %v, want *HTTPError", err, err)
	}
	if he.StatusCode != 400 {
		t.Errorf("StatusCode = %d", he.StatusCode)
	}
	if got != (sampleOut{}) {
		t.Errorf("CompleteJSON must return zero T on error, got %+v", got)
	}
	if n.Load() != 1 {
		t.Errorf("calls = %d, want 1 (no fall through)", n.Load())
	}
	logs := logBuf.String()
	if strings.Contains(logs, testAPIKey) {
		t.Errorf("log leaked API key: %s", logs)
	}
	if !strings.Contains(logs, "llm structured-output schema rejected; not falling through") {
		t.Errorf("missing schema-rejected Info log: %s", logs)
	}
	if !strings.Contains(logs, "tier=json_schema") {
		t.Errorf("missing tier in logs: %s", logs)
	}
	if !strings.Contains(logs, "status=400") {
		t.Errorf("missing status in logs: %s", logs)
	}
	if !strings.Contains(logs, "Invalid schema") {
		t.Errorf("missing body excerpt in logs: %s", logs)
	}
	if !strings.Contains(logs, "[redacted]") {
		t.Errorf("excerpt must redact the API key: %s", logs)
	}
	if strings.Contains(logs, "will not retry this tier") {
		t.Errorf("must not memoize a schema compilation 400: %s", logs)
	}

	_, _, err = CompleteJSON[sampleOut](context.Background(), c, req)
	if err == nil {
		t.Fatal("second call expected HTTP error")
	}
	if n.Load() != 2 {
		t.Errorf("second-call total = %d, want 2 (tier 1 not memoised as unsupported)", n.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("bodies = %d, want 2", len(bodies))
	}
	if _, ok := bodies[1]["response_format"]; !ok {
		t.Fatal("second request skipped tier 1; schema 400 must not be memoised")
	}
}

func TestFakeCompleteJSONRejectsMissingRequired(t *testing.T) {
	f := NewFake(map[string]string{"review": `{"title":"only"}`})
	got, _, err := CompleteJSON[sampleOut](context.Background(), f, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected schema error from Fake")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
	if got != (sampleOut{}) {
		t.Errorf("CompleteJSON must return zero T on error, got %+v", got)
	}
}

func TestFailedHTTPDoesNotIncrementUnknownCalls(t *testing.T) {
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"nope"}`))
	})
	_, _, err := CompleteJSON[sampleOut](context.Background(), c, Request{
		Role: "review", User: "u", Schema: sampleOutSchema(),
	})
	if err == nil {
		t.Fatal("expected HTTP error")
	}
	sum := c.Usage()
	if sum.UnknownCalls != 0 {
		t.Errorf("UnknownCalls = %d, want 0", sum.UnknownCalls)
	}
	if sum.CompletionsByTier[TierExtract] != 0 {
		t.Errorf("CompletionsByTier[extract] = %d, want 0 on failed call", sum.CompletionsByTier[TierExtract])
	}
}

type dialRefuseTransport struct {
	n atomic.Int32
}

func (d *dialRefuseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	d.n.Add(1)
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

func TestUnreachableEndpointStopsFurtherHTTP(t *testing.T) {
	cfg := testLLMConfig("http://127.0.0.1:1/v1")
	cfg.StructuredOutput = config.StructuredOutputNone
	cfg.MaxRetries = 2
	rt := &dialRefuseTransport{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := NewOpenAIWithHTTP(cfg, "", log, &http.Client{Transport: rt})
	if err != nil {
		t.Fatalf("NewOpenAIWithHTTP: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	c.sleep = func(context.Context, time.Duration) error { return nil }

	_, err = c.Complete(context.Background(), Request{Role: "review", User: "u"})
	if err == nil {
		t.Fatal("first Complete: want dial error")
	}
	if !isEndpointUnreachable(err) {
		t.Fatalf("first error not unreachable: %v", err)
	}
	if got := rt.n.Load(); got != 1 {
		t.Fatalf("dials after first Complete = %d, want 1 (no retry budget on a dead endpoint)", got)
	}

	_, err = c.Complete(context.Background(), Request{Role: "review", User: "u"})
	if err == nil {
		t.Fatal("second Complete: want dead-endpoint error")
	}
	if !strings.Contains(err.Error(), "skipping further HTTP") {
		t.Errorf("second error = %v, want skipping further HTTP", err)
	}
	if got := rt.n.Load(); got != 1 {
		t.Fatalf("dials after second Complete = %d, want 1", got)
	}
}

func TestHTTP500DoesNotMarkEndpointDead(t *testing.T) {
	var n atomic.Int32
	cfg := testLLMConfig("")
	cfg.StructuredOutput = config.StructuredOutputNone
	cfg.MaxRetries = 0
	c, _ := newTestClient(t, cfg, "", nil, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		decodeBody(t, r)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	_, err := c.Complete(context.Background(), Request{Role: "review", User: "u"})
	if err == nil {
		t.Fatal("first Complete: want 500")
	}
	_, err = c.Complete(context.Background(), Request{Role: "review", User: "u"})
	if err == nil {
		t.Fatal("second Complete: want 500")
	}
	if got := n.Load(); got != 2 {
		t.Fatalf("HTTP calls = %d, want 2 (500 is request-scoped)", got)
	}
}

func TestIsEndpointUnreachable(t *testing.T) {
	dial := &TransportError{Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
	if !isEndpointUnreachable(dial) {
		t.Error("dial refused must be unreachable")
	}
	read := &TransportError{Err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}}
	if isEndpointUnreachable(read) {
		t.Error("read reset after connect must not be unreachable")
	}
	if isEndpointUnreachable(&HTTPError{StatusCode: 500}) {
		t.Error("HTTP 500 must not be unreachable")
	}
}
