package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gitlab.local/tools/codereview/internal/config"
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model             string             `json:"model"`
	Messages          []chatMessage      `json:"messages"`
	Temperature       float64            `json:"temperature"`
	TopP              *float64           `json:"top_p,omitempty"`
	Seed              int                `json:"seed"`
	MaxTokens         int                `json:"max_tokens,omitempty"`
	Stop              []string           `json:"stop,omitempty"`
	Stream            bool               `json:"stream"`
	ResponseFormat    *responseFormat    `json:"response_format,omitempty"`
	StructuredOutputs *structuredOutputs `json:"structured_outputs,omitempty"`
}

type responseFormat struct {
	Type       string         `json:"type"`
	JSONSchema *jsonSchemaFmt `json:"json_schema,omitempty"`
}

type jsonSchemaFmt struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict"`
}

type structuredOutputs struct {
	JSON json.RawMessage `json:"json"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

func (c *Client) Complete(ctx context.Context, req Request) (Response, error) {
	if c == nil {
		return Response{}, fmt.Errorf("llm: nil client")
	}
	if err := ctx.Err(); err != nil {
		return Response{}, fmt.Errorf("llm: %w", err)
	}
	if err := c.deadErr(); err != nil {
		return Response{}, err
	}
	profile := c.resolveRole(req.Role)
	schemaJSON := json.RawMessage(nil)
	schemaName := ""
	if req.Schema != nil {
		schemaName = req.Schema.Name
		prepared, err := PrepareSchema(req.Schema.JSON)
		if err != nil {
			return Response{}, err
		}
		schemaJSON = prepared
	}

	callCtx, cancel := c.withCallTimeout(ctx)
	defer cancel()

	schemaTries := 1 + c.schemaRetries()
	var lastErr error
	httpAttempts := 0
	messages := c.messages(req)
	for attempt := 0; attempt < schemaTries; attempt++ {
		if err := callCtx.Err(); err != nil {
			return Response{}, fmt.Errorf("llm: %w", err)
		}
		msgs := messages
		if attempt > 0 {
			msgs = append(append([]chatMessage(nil), messages...), chatMessage{Role: "user", Content: schemaRetryHint})
			c.log.Info("llm schema retry", "role", req.Role, "attempt", attempt+1)
		}
		rawResp, n, err := c.completeTiers(callCtx, profile, msgs, req.Stop, schemaName, schemaJSON)
		httpAttempts += n
		if err != nil {
			return Response{Attempts: httpAttempts, Usage: rawResp.Usage, Model: rawResp.Model, Tier: rawResp.Tier}, err
		}
		c.addUsage(rawResp.Usage)
		text := rawResp.Text
		if req.Schema == nil {
			c.noteAcceptedTier(rawResp.Tier)
			c.log.Info("llm complete", "role", req.Role, "model", rawResp.Model, "tier", rawResp.Tier.String(), "attempts", httpAttempts)
			return Response{Text: text, Model: rawResp.Model, Usage: rawResp.Usage, Attempts: httpAttempts, Tier: rawResp.Tier}, nil
		}
		extracted, err := ExtractJSON(text)
		if err != nil {
			lastErr = err
			c.log.Debug("llm extract failed", "err", err.Error(), "excerpt", capString(c.redact(text), debugBodyCap))
			continue
		}
		extracted, err = DropUnknownEnumItems(req.Schema.JSON, extracted)
		if err != nil {
			lastErr = err
			c.log.Debug("llm schema invalid", "err", err.Error(), "excerpt", capString(c.redact(string(extracted)), debugBodyCap))
			continue
		}
		if err := Validate(req.Schema.JSON, extracted); err != nil {
			lastErr = err
			c.log.Debug("llm schema invalid", "err", err.Error(), "excerpt", capString(c.redact(string(extracted)), debugBodyCap))
			continue
		}
		c.noteAcceptedTier(rawResp.Tier)
		c.log.Info("llm complete", "role", req.Role, "model", rawResp.Model, "tier", rawResp.Tier.String(), "attempts", httpAttempts)
		c.log.Debug("llm completion excerpt", "excerpt", capString(c.redact(string(extracted)), debugBodyCap))
		return Response{Text: string(extracted), Model: rawResp.Model, Usage: rawResp.Usage, Attempts: httpAttempts, Tier: rawResp.Tier}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("llm: schema validation failed")
	}
	return Response{Attempts: httpAttempts}, lastErr
}

func (c *Client) completeTiers(ctx context.Context, profile config.RoleConfig, messages []chatMessage, stop []string, schemaName string, schema json.RawMessage) (Response, int, error) {
	start := c.startTier(schema != nil)
	attempts := 0
	var last error
	for tier := start; tier <= TierExtract; tier++ {
		if c.tierFailed(tier) && tier < TierExtract {
			continue
		}
		body, err := c.buildRequest(profile, messages, stop, schemaName, schema, tier)
		if err != nil {
			return Response{}, attempts, err
		}
		resp, n, err := c.postWithRetry(ctx, body)
		attempts += n
		if err == nil {
			resp.Tier = tier
			return resp, attempts, nil
		}
		var tu *tierUnsupportedError
		if errors.As(err, &tu) && tier < TierExtract {
			c.markFailed(tier, tu)
			last = err
			continue
		}
		c.logSchemaHTTPError(tier, err)
		return Response{Usage: resp.Usage, Model: resp.Model}, attempts, err
	}
	if last == nil {
		last = fmt.Errorf("llm: no structured-output tier succeeded")
	}
	return Response{}, attempts, last
}

func (c *Client) buildRequest(profile config.RoleConfig, messages []chatMessage, stop []string, schemaName string, schema json.RawMessage, tier Tier) ([]byte, error) {
	seed := defaultSeed
	if profile.Seed != nil {
		seed = *profile.Seed
	}
	maxTok := profile.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultMaxTokens
	}
	req := chatRequest{
		Model:       profile.Model,
		Messages:    messages,
		Temperature: profile.Temperature,
		TopP:        profile.TopP,
		Seed:        seed,
		MaxTokens:   maxTok,
		Stop:        stop,
		Stream:      false,
	}
	if schema != nil {
		switch tier {
		case TierJSONSchema:
			name := schemaName
			if name == "" {
				name = "crev"
			}
			req.ResponseFormat = &responseFormat{
				Type: "json_schema",
				JSONSchema: &jsonSchemaFmt{
					Name:   name,
					Schema: schema,
					Strict: true,
				},
			}
		case TierVLLMStructured:
			req.StructuredOutputs = &structuredOutputs{JSON: schema}
		}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("llm: encode request: %w", err)
	}
	return raw, nil
}

func (c *Client) postWithRetry(ctx context.Context, body []byte) (Response, int, error) {
	maxRetries := c.cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	var lastResp Response
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return lastResp, attempt, fmt.Errorf("llm: %w", err)
		}
		if err := c.deadErr(); err != nil {
			return lastResp, attempt, err
		}
		resp, retryable, delay, err := c.roundTrip(ctx, body)
		lastResp = resp
		if err == nil {
			return resp, attempt + 1, nil
		}
		lastErr = err
		if isEndpointUnreachable(err) {
			// Dial/DNS never completed. Further attempts at this URL are
			// the same failure, including the rest of this Complete's
			// retry budget. HTTP 5xx/429 stay request-scoped and retry.
			c.markEndpointDead(err)
			return resp, attempt + 1, err
		}
		if !retryable || attempt == maxRetries {
			return resp, attempt + 1, err
		}
		if delay <= 0 {
			delay = c.backoff(attempt)
		}
		if waitErr := c.wait(ctx, delay); waitErr != nil {
			return resp, attempt + 1, fmt.Errorf("llm: %w", waitErr)
		}
		c.log.Info("llm retry", "attempt", attempt+2, "err", c.redact(err.Error()))
	}
	return lastResp, maxRetries + 1, lastErr
}

func (c *Client) deadErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endpointErr == nil {
		return nil
	}
	return fmt.Errorf("llm: endpoint unreachable; skipping further HTTP: %w", c.endpointErr)
}

func (c *Client) markEndpointDead(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endpointErr != nil {
		return
	}
	c.endpointErr = err
	c.log.Info("llm endpoint unreachable; skipping further HTTP", "err", c.redact(err.Error()))
}

// isEndpointUnreachable is true when no TCP connection was established.
// Evidence: *net.OpError with Op "dial", *net.DNSError, or ECONNREFUSED /
// EHOSTUNREACH / ENETUNREACH / ENETDOWN. HTTP status errors, 429, 5xx,
// and read/write timeouts after connect are request-specific and stay
// retryable. Caller cancel is not this.
func isEndpointUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.ENETDOWN) {
		return true
	}
	return false
}

func (c *Client) roundTrip(ctx context.Context, body []byte) (Response, bool, time.Duration, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, false, 0, fmt.Errorf("llm: new request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	c.saveDump(httpReq, body)

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, false, 0, fmt.Errorf("llm: %w", ctx.Err())
		}
		return Response{}, true, 0, &TransportError{Err: err}
	}
	// Body is consumed below; Close error is not actionable after a completed read.
	defer func() { _ = httpResp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, false, 0, fmt.Errorf("llm: %w", ctx.Err())
		}
		// Body read failed after a connection: request-scoped, not a dead endpoint.
		return Response{}, true, 0, &TransportError{Err: err}
	}
	if len(raw) > maxResponseBody {
		// Remainder must be drained so HTTP/1.1 can reuse the connection.
		_, _ = io.Copy(io.Discard, httpResp.Body)
		return Response{}, false, 0, fmt.Errorf("llm: response body exceeded %d-byte cap", maxResponseBody)
	}

	if httpResp.StatusCode == http.StatusTooManyRequests || httpResp.StatusCode >= 500 {
		he := &HTTPError{StatusCode: httpResp.StatusCode, Excerpt: c.excerpt(raw)}
		delay, _ := parseRetryAfter(httpResp.Header.Get("Retry-After"))
		return Response{}, true, delay, he
	}
	if httpResp.StatusCode == http.StatusBadRequest || httpResp.StatusCode == http.StatusUnprocessableEntity {
		he := &HTTPError{StatusCode: httpResp.StatusCode, Excerpt: c.excerpt(raw)}
		if constrainedRequest(body) && classifyConstrainedHTTPError(he.Excerpt) == constrainedUnsupportedField {
			return Response{}, false, 0, &tierUnsupportedError{status: httpResp.StatusCode, err: he}
		}
		return Response{}, false, 0, he
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return Response{}, false, 0, &HTTPError{StatusCode: httpResp.StatusCode, Excerpt: c.excerpt(raw)}
	}

	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if ctx.Err() != nil {
			return Response{}, false, 0, fmt.Errorf("llm: %w", ctx.Err())
		}
		return Response{}, false, 0, fmt.Errorf("llm: decode response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return Response{Model: parsed.Model}, false, 0, &NoChoicesError{}
	}
	out := Response{Text: parsed.Choices[0].Message.Content, Model: parsed.Model}
	if parsed.Usage != nil {
		out.Usage = Usage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
			Present:          true,
		}
	}
	return out, false, 0, nil
}

func constrainedRequest(body []byte) bool {
	return bytes.Contains(body, []byte(`"response_format"`)) || bytes.Contains(body, []byte(`"structured_outputs"`))
}

// constrainedErrorKind is the conservative classification of HTTP 400/422
// on a request that included response_format or structured_outputs.
type constrainedErrorKind int

const (
	// constrainedSchemaProblem: fail the call, do not memoize, do not fall through.
	constrainedSchemaProblem constrainedErrorKind = iota
	// constrainedUnsupportedField: memoize the tier and try the next one.
	constrainedUnsupportedField
)

// classifyConstrainedHTTPError distinguishes "this server does not accept
// this constrained-decoding field" from "our schema failed to compile".
//
// The match is a substring heuristic on the (already redacted, capped)
// response body. Conservative rule: unconstrained generation is a
// false-positive-control regression, so anything that is not clearly an
// unknown-parameter rejection is treated as a schema problem and fails
// the call rather than silently dropping to extract.
//
// Schema compilation (fail the call) if the body contains any of:
// invalid schema, unknown keyword, $ref, $defs, failed to compile,
// schema compilation, or "keyword" other than "unexpected keyword argument".
// Bare "schema" / "json_schema" are not compilation markers: servers that
// reject the field itself often echo `json_schema` in
// "Unknown parameter: json_schema".
//
// Unknown-parameter (fall through) only if there is no compilation marker
// and the body names an unknown/unsupported request parameter
// ("unknown parameter", "not supported", "response_format unknown", …).
//
// Empty, generic ("bad request"), or otherwise ambiguous bodies fail closed.
func classifyConstrainedHTTPError(excerpt string) constrainedErrorKind {
	lower := strings.ToLower(excerpt)
	if looksLikeSchemaCompilation(lower) {
		return constrainedSchemaProblem
	}
	if looksLikeUnknownParameter(lower) {
		return constrainedUnsupportedField
	}
	return constrainedSchemaProblem
}

func looksLikeSchemaCompilation(lower string) bool {
	if strings.Contains(lower, "$ref") || strings.Contains(lower, "$defs") {
		return true
	}
	if strings.Contains(lower, "invalid schema") {
		return true
	}
	if strings.Contains(lower, "unknown keyword") {
		return true
	}
	if strings.Contains(lower, "schema compilation") || strings.Contains(lower, "failed to compile") {
		return true
	}
	if strings.Contains(lower, "keyword") && !strings.Contains(lower, "unexpected keyword argument") {
		return true
	}
	return false
}

func looksLikeUnknownParameter(lower string) bool {
	markers := []string{
		"unknown parameter",
		"unknown field",
		"extra field",
		"extra inputs are not permitted",
		"unexpected keyword argument",
		"not a valid parameter",
		"is not supported",
		"not supported",
		"unrecognized",
		"unexpected field",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	if strings.Contains(lower, "unknown") && (strings.Contains(lower, "response_format") || strings.Contains(lower, "structured_outputs")) {
		return true
	}
	return false
}

func (c *Client) withCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	d := time.Duration(c.cfg.Timeout)
	if d <= 0 {
		d = defaultCallTimeout
	}
	return context.WithTimeout(ctx, d)
}

func (c *Client) schemaRetries() int {
	if c.cfg.SchemaRetries != nil {
		if *c.cfg.SchemaRetries < 0 {
			return 0
		}
		return *c.cfg.SchemaRetries
	}
	return defaultSchemaRetries
}

func (c *Client) startTier(hasSchema bool) Tier {
	if !hasSchema {
		return TierExtract
	}
	switch c.cfg.StructuredOutput {
	case config.StructuredOutputNone:
		return TierExtract
	case config.StructuredOutputVLLM:
		return TierVLLMStructured
	default:
		return TierJSONSchema
	}
}

func (c *Client) tierFailed(t Tier) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed[t]
}

func (c *Client) markFailed(t Tier, tu *tierUnsupportedError) {
	if t >= TierExtract {
		return
	}
	c.mu.Lock()
	c.failed[t] = true
	c.mu.Unlock()
	status := 0
	excerpt := ""
	if tu != nil {
		status = tu.status
		var he *HTTPError
		if errors.As(tu, &he) {
			excerpt = he.Excerpt
		}
	}
	c.log.Info("llm structured-output tier failed; will not retry this tier",
		"tier", t.String(), "status", status, "excerpt", excerpt)
}

func (c *Client) logSchemaHTTPError(tier Tier, err error) {
	if tier >= TierExtract {
		return
	}
	var he *HTTPError
	if !errors.As(err, &he) {
		return
	}
	if he.StatusCode != http.StatusBadRequest && he.StatusCode != http.StatusUnprocessableEntity {
		return
	}
	c.log.Info("llm structured-output schema rejected; not falling through",
		"tier", tier.String(), "status", he.StatusCode, "excerpt", he.Excerpt)
}

func (c *Client) resolveRole(role string) config.RoleConfig {
	if r, ok := c.cfg.Roles[role]; ok && r.Model != "" {
		return applyRoleDefaults(r)
	}
	def := c.cfg.DefaultRole
	if def == "" {
		def = "review"
	}
	if r, ok := c.cfg.Roles[def]; ok && r.Model != "" {
		c.log.Info("llm role fallback", "requested", role, "fallback", def)
		return applyRoleDefaults(r)
	}
	c.log.Info("llm role fallback", "requested", role, "fallback", "builtin")
	seed := defaultSeed
	return config.RoleConfig{Model: builtinModel, Temperature: 0, MaxTokens: defaultMaxTokens, Seed: &seed}
}

func applyRoleDefaults(r config.RoleConfig) config.RoleConfig {
	if r.Seed == nil {
		s := defaultSeed
		r.Seed = &s
	}
	if r.MaxTokens <= 0 {
		r.MaxTokens = defaultMaxTokens
	}
	return r
}

func (c *Client) messages(req Request) []chatMessage {
	var msgs []chatMessage
	if req.System != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: req.System})
	}
	if req.User != "" {
		msgs = append(msgs, chatMessage{Role: "user", Content: req.User})
	}
	return msgs
}

func (c *Client) addUsage(u Usage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u.Present {
		c.usage.PromptTokens += u.PromptTokens
		c.usage.CompletionTokens += u.CompletionTokens
		c.usage.TotalTokens += u.TotalTokens
		c.usage.Present = true
	} else {
		c.usage.UnknownCalls++
	}
}

func (c *Client) noteAcceptedTier(t Tier) {
	if t < TierJSONSchema || int(t) >= 4 {
		return
	}
	c.mu.Lock()
	c.usage.CompletionsByTier[t]++
	c.mu.Unlock()
}

func (c *Client) backoff(attempt int) time.Duration {
	initial := defaultInitialBack
	if c.cfg.InitialBackoff != nil {
		initial = time.Duration(*c.cfg.InitialBackoff)
	}
	max := defaultMaxBackoff
	if c.cfg.MaxBackoff != nil {
		max = time.Duration(*c.cfg.MaxBackoff)
	}
	d := initial
	for i := 0; i < attempt; i++ {
		if d > max/2 {
			d = max
			break
		}
		d *= 2
	}
	if d > max {
		d = max
	}
	return c.jitter(attempt, d)
}

func defaultJitter(attempt int, base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	span := int64(base / 5)
	if span <= 0 {
		return base
	}
	_ = attempt
	return base + time.Duration(rand.Int64N(span+1))
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if dl, ok := ctx.Deadline(); ok {
		remain := time.Until(dl)
		if remain <= 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return context.DeadlineExceeded
		}
		if d > remain {
			if err := ctx.Err(); err != nil {
				return err
			}
			return context.DeadlineExceeded
		}
	}
	if c.sleep == nil {
		return defaultSleep(ctx, d)
	}
	return c.sleep(ctx, d)
}

func parseRetryAfter(h string) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}
	if sec, err := strconv.Atoi(h); err == nil {
		if sec < 0 {
			return 0, false
		}
		return time.Duration(sec) * time.Second, true
	}
	if t, err := http.ParseTime(h); err == nil {
		d := time.Until(t)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func (c *Client) redact(s string) string {
	if c.apiKey == "" || !strings.Contains(s, c.apiKey) {
		return s
	}
	return strings.ReplaceAll(s, c.apiKey, redacted)
}

func redactAuth(v string) string {
	if strings.HasPrefix(strings.ToLower(v), "bearer ") {
		return "Bearer " + redacted
	}
	if v != "" {
		return redacted
	}
	return v
}

func (c *Client) excerpt(b []byte) string {
	s := c.redact(string(b))
	if len(s) > errorExcerptCap {
		return s[:errorExcerptCap] + stderrTruncMark
	}
	return s
}

func capString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + stderrTruncMark
}

func (c *Client) saveDump(req *http.Request, body []byte) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", req.Method, req.URL.String())
	for k, vs := range req.Header {
		for _, v := range vs {
			if strings.EqualFold(k, "Authorization") {
				v = redactAuth(v)
			}
			v = c.redact(v)
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	b.WriteString("\n")
	b.WriteString(capString(c.redact(string(body)), debugBodyCap))
	dump := b.String()
	c.mu.Lock()
	c.dump = dump
	c.mu.Unlock()
	c.log.Debug("llm http request", "method", req.Method, "url", req.URL.String(), "body_excerpt", capString(c.redact(string(body)), debugBodyCap))
}

var _ Completer = (*Client)(nil)
