package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gitlab.local/tools/codereview/internal/config"
)

const (
	defaultCallTimeout   = 120 * time.Second
	defaultInitialBack   = 500 * time.Millisecond
	defaultMaxBackoff    = 8 * time.Second
	defaultSchemaRetries = 1
	defaultSeed          = 1
	defaultMaxTokens     = 2048
	builtinModel         = "Qwen2.5-Coder-14B-Instruct"

	maxResponseBody = 16 << 20
	errorExcerptCap = 8 << 10
	debugBodyCap    = 512
	stderrTruncMark = "\n...[truncated]...\n"
	schemaRetryHint = "Your previous reply was not valid JSON for the requested schema. Reply with JSON only, matching the schema exactly."
	redacted        = "[redacted]"
)

// Completer is implemented by Client and Fake. Go interfaces cannot have
// generic methods; CompleteJSON is a package-level function on this surface.
type Completer interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Usage() Usage
	Close() error
}

type Schema struct {
	Name string
	JSON json.RawMessage
}

type Request struct {
	Role   string
	System string
	User   string
	Schema *Schema
	Stop   []string
}

type Usage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Present          bool
	UnknownCalls     int
	// CompletionsByTier counts successful Complete calls that produced an
	// accepted body, indexed by Tier (1=json_schema, 2=vllm_structured_outputs,
	// 3=extract). T18/T22 can report an unconstrained review from index 3
	// without parsing logs. Failed HTTP calls do not increment this.
	CompletionsByTier [4]int
}

type Response struct {
	Text     string
	Model    string
	Usage    Usage
	Attempts int
	Tier     Tier
}

type Tier int

const (
	TierJSONSchema     Tier = 1
	TierVLLMStructured Tier = 2
	TierExtract        Tier = 3
)

func (t Tier) String() string {
	switch t {
	case TierJSONSchema:
		return "json_schema"
	case TierVLLMStructured:
		return "vllm_structured_outputs"
	case TierExtract:
		return "extract"
	default:
		return fmt.Sprintf("tier-%d", int(t))
	}
}

// Client is an OpenAI-compatible chat-completions client aimed at vLLM.
// It is safe for concurrent use; it does not itself limit concurrency.
type Client struct {
	cfg      config.LLM
	apiKey   string
	log      *slog.Logger
	http     *http.Client
	endpoint string

	mu          sync.Mutex
	failed      [4]bool
	endpointErr error
	usage       Usage
	dump        string
	closed      bool

	sleep  func(context.Context, time.Duration) error
	jitter func(attempt int, base time.Duration) time.Duration
}

func NewOpenAI(cfg config.LLM, apiKey string, log *slog.Logger) (*Client, error) {
	return NewOpenAIWithHTTP(cfg, apiKey, log, nil)
}

func NewOpenAIWithHTTP(cfg config.LLM, apiKey string, log *slog.Logger, hc *http.Client) (*Client, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("llm: empty endpoint")
	}
	if _, err := url.ParseRequestURI(cfg.BaseURL); err != nil {
		return nil, fmt.Errorf("llm: endpoint: %w", err)
	}
	if log == nil {
		log = slog.Default()
	}
	timeout := time.Duration(cfg.Timeout)
	if timeout <= 0 {
		timeout = defaultCallTimeout
	}
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	c := &Client{
		cfg:      cfg,
		apiKey:   apiKey,
		log:      log,
		http:     hc,
		endpoint: strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions",
		sleep:    defaultSleep,
		jitter:   defaultJitter,
	}
	return c, nil
}

func (c *Client) Close() error {
	if c == nil {
		return fmt.Errorf("llm: nil client")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
	return nil
}

func (c *Client) Usage() Usage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usage
}

func (c *Client) LastRequestDump() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dump
}

func CompleteJSON[T any](ctx context.Context, c Completer, req Request) (T, Response, error) {
	var zero T
	if req.Schema == nil {
		return zero, Response{}, fmt.Errorf("llm: CompleteJSON requires a schema")
	}
	resp, err := c.Complete(ctx, req)
	if err != nil {
		return zero, resp, err
	}
	var out T
	if err := json.Unmarshal([]byte(resp.Text), &out); err != nil {
		return zero, resp, fmt.Errorf("llm: decode: %w", err)
	}
	return out, resp, nil
}

func Decode[T any](text string) (T, error) {
	var zero T
	raw, err := ExtractJSON(text)
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("llm: decode: %w", err)
	}
	return out, nil
}

func defaultSleep(ctx context.Context, d time.Duration) error {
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
