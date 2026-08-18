package context

import (
	gocontext "context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/version"
)

const (
	defaultMCPStartupTimeout = 15 * time.Second
	defaultMCPCallTimeout    = 30 * time.Second

	// mcpTerminateDuration is how long CommandTransport waits after closing
	// stdin (and again after SIGTERM) before escalating. The SDK default is
	// 5s per wait; failed-handshake Close runs on Fetch's return path, so
	// that default would outlive a cancelled caller by seconds. 400ms is
	// enough for a well-behaved child to exit after stdin close or SIGTERM,
	// and short enough that a cancelled review job is not delayed by the
	// SDK default. Not configurable: this is process-teardown grace, not
	// an operator handshake/call timeout, and a new overlay field would
	// expand the Task 1 pointer-timeout contract without a product need.
	mcpTerminateDuration = 400 * time.Millisecond
)

// MCPToolMapping is the CodeCortex-shaped default kind→tool table.
// Operators override it per provider via config mapping; nothing else
// in this file is CodeCortex-specific.
var MCPToolMapping = map[Kind]string{
	KindDefinitions: "get_patch_context",
	KindCallers:     "get_impact_graph",
	KindImpact:      "get_impact_graph",
	KindTests:       "get_test_context",
	KindAPIContract: "get_api_contract",
}

type MCPOption func(*mcpProvider)

// WithTransport injects a transport so tests can use the SDK in-memory pair
// instead of launching a subprocess. The SDK transport is one-shot: a
// reconnect attempt will try Connect again and then degrade.
func WithTransport(t mcp.Transport) MCPOption {
	return func(p *mcpProvider) {
		p.newTransport = func() mcp.Transport { return t }
	}
}

type mcpProvider struct {
	name           string
	enabled        bool
	tools          map[string]struct{}
	mapping        map[Kind]string
	startupTimeout time.Duration
	callTimeout    time.Duration
	secrets        []string
	log            *slog.Logger

	newTransport func() mcp.Transport

	// mu guards session, client, and closed. Handshake (Connect) runs while
	// holding mu, so concurrent first Fetch calls and Close queue behind
	// min(caller, startupTimeout). CallTool runs without mu after a session
	// exists. Holding the lock across the I/O wait was kept instead of
	// single-flight without it: session assignment stays exclusive, and MCP
	// is optional so startup queueing is acceptable.
	mu      sync.Mutex
	client  *mcp.Client
	session *mcp.ClientSession
	closed  bool
}

func NewMCP(cfg config.ContextProvider, log *slog.Logger, opts ...MCPOption) (Provider, error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("mcp provider name: must not be empty")
	}
	p := &mcpProvider{
		name:           cfg.Name,
		enabled:        cfg.Enabled,
		tools:          make(map[string]struct{}, len(cfg.Tools)),
		mapping:        copyDefaultMapping(),
		startupTimeout: defaultMCPStartupTimeout,
		callTimeout:    defaultMCPCallTimeout,
		log:            log,
	}
	if p.log == nil {
		p.log = slog.New(slog.DiscardHandler)
	}
	for _, t := range cfg.Tools {
		p.tools[t] = struct{}{}
	}
	for kind, tool := range cfg.Mapping {
		if _, ok := p.tools[tool]; !ok {
			return nil, fmt.Errorf("mcp provider %s: mapping[%s]: tool %q is not on the allowlist", cfg.Name, kind, tool)
		}
		p.mapping[Kind(kind)] = tool
	}
	if cfg.StartupTimeout != nil {
		p.startupTimeout = time.Duration(*cfg.StartupTimeout)
	}
	if cfg.CallTimeout != nil {
		p.callTimeout = time.Duration(*cfg.CallTimeout)
	} else if cfg.Timeout > 0 {
		p.callTimeout = time.Duration(cfg.Timeout)
	}
	p.secrets = envSecrets(cfg.Env)
	for _, opt := range opts {
		opt(p)
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("mcp provider %s: timeout: must be positive", cfg.Name)
	}
	if cfg.StartupTimeout != nil && *cfg.StartupTimeout <= 0 {
		return nil, fmt.Errorf("mcp provider %s: startup_timeout: must be positive", cfg.Name)
	}
	if cfg.CallTimeout != nil && *cfg.CallTimeout <= 0 {
		return nil, fmt.Errorf("mcp provider %s: call_timeout: must be positive", cfg.Name)
	}
	if p.newTransport == nil {
		if cfg.Command == "" {
			return nil, fmt.Errorf("mcp provider %s: command: must not be empty", cfg.Name)
		}
		p.newTransport = func() mcp.Transport {
			return &mcp.CommandTransport{
				Command:           mcpCommand(cfg),
				TerminateDuration: mcpTerminateDuration,
			}
		}
	}
	return p, nil
}

func copyDefaultMapping() map[Kind]string {
	out := make(map[Kind]string, len(MCPToolMapping))
	for k, v := range MCPToolMapping {
		out[k] = v
	}
	return out
}

func envSecrets(env map[string]string) []string {
	var out []string
	for _, v := range env {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func mcpCommand(cfg config.ContextProvider) *exec.Cmd {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Dir = cfg.WorkDir
	secrets := envSecrets(cfg.Env)
	if len(cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	// Discard after redaction so CI logs never inherit subprocess output
	// that may contain env tokens. Operators debug the MCP server itself.
	cmd.Stderr = &redactingWriter{w: io.Discard, secrets: secrets}
	return cmd
}

type redactingWriter struct {
	w       io.Writer
	secrets []string
}

func (w *redactingWriter) Write(p []byte) (int, error) {
	s := string(p)
	for _, secret := range w.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	if _, err := io.WriteString(w.w, s); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (p *mcpProvider) Name() string { return p.name }

func (p *mcpProvider) Fetch(ctx gocontext.Context, req Request) (Pack, error) {
	if p == nil {
		return Pack{}, fmt.Errorf("fetch mcp: nil receiver")
	}
	if err := ctx.Err(); err != nil {
		return p.degrade("caller context: " + err.Error()), nil
	}
	if p.closedLocked() {
		return p.degrade("closed"), nil
	}
	if !p.enabled {
		return p.degrade("disabled"), nil
	}
	tool, ok := p.mapping[req.Kind]
	if !ok || tool == "" {
		return p.degrade(fmt.Sprintf("no tool mapped for kind %q", req.Kind)), nil
	}
	if _, allowed := p.tools[tool]; !allowed {
		return p.degrade(fmt.Sprintf("tool %q is not on the allowlist", tool)), nil
	}

	session, err := p.ensureSession(ctx)
	if err != nil {
		return p.degrade("connect: " + err.Error()), nil
	}

	res, err := p.callTool(ctx, session, tool, req)
	if err != nil && isBrokenSession(err) {
		session, recErr := p.reconnect(ctx)
		if recErr != nil {
			return p.degrade("reconnect: " + recErr.Error()), nil
		}
		res, err = p.callTool(ctx, session, tool, req)
	}
	if err != nil {
		return p.degrade(fmt.Sprintf("call %s: %s", tool, err.Error())), nil
	}
	if res == nil || res.IsError {
		return p.degrade(fmt.Sprintf("tool %s returned an error: %s", tool, toolErrorText(res))), nil
	}
	items, freshness, notes := packFromToolResult(res)
	for i := range items {
		items[i].Provider = p.name
		items[i].Kind = req.Kind
		items[i].Path = p.redact(items[i].Path)
		items[i].Symbol = p.redact(items[i].Symbol)
		items[i].Content = p.redact(items[i].Content)
	}
	var tokens int
	items, tokens = PackItems(items, req.BudgetTokens)
	for i := range notes {
		notes[i] = p.redact(notes[i])
	}
	return Pack{
		Items:           items,
		Freshness:       freshness,
		Providers:       []string{p.name},
		TokensEstimated: tokens,
		Notes:           notes,
	}, nil
}

func (p *mcpProvider) callTool(ctx gocontext.Context, session *mcp.ClientSession, tool string, req Request) (*mcp.CallToolResult, error) {
	callCtx, cancel := gocontext.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	res, err := session.CallTool(callCtx, &mcp.CallToolParams{
		Name:      tool,
		Arguments: argsFrom(req),
	})
	return res, err
}

func (p *mcpProvider) Close() error {
	if p == nil {
		return fmt.Errorf("close mcp: nil receiver")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if p.session == nil {
		return nil
	}
	err := p.session.Close()
	p.session = nil
	if err != nil {
		return fmt.Errorf("close mcp %s: %w", p.name, err)
	}
	return nil
}

func (p *mcpProvider) closedLocked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *mcpProvider) ensureSession(ctx gocontext.Context) (*mcp.ClientSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, fmt.Errorf("provider closed")
	}
	if p.session != nil {
		return p.session, nil
	}
	return p.connectLocked(ctx)
}

func (p *mcpProvider) reconnect(ctx gocontext.Context) (*mcp.ClientSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, fmt.Errorf("provider closed")
	}
	var closeErr error
	if p.session != nil {
		closeErr = p.session.Close()
		p.session = nil
		if closeErr != nil {
			p.log.Debug("mcp previous session close", "provider", p.name, "err", p.redact(closeErr.Error()))
		}
	}
	session, err := p.connectLocked(ctx)
	if err != nil && closeErr != nil {
		return nil, fmt.Errorf("close previous session: %s: %w", p.redact(closeErr.Error()), err)
	}
	return session, err
}

func (p *mcpProvider) connectLocked(ctx gocontext.Context) (*mcp.ClientSession, error) {
	if p.newTransport == nil {
		return nil, fmt.Errorf("no transport")
	}
	connCtx, cancel := gocontext.WithTimeout(ctx, p.startupTimeout)
	defer cancel()
	if p.client == nil {
		p.client = mcp.NewClient(&mcp.Implementation{Name: "crev", Version: version.Version}, nil)
	}
	session, err := p.client.Connect(connCtx, p.newTransport(), nil)
	if err != nil {
		return nil, fmt.Errorf("handshake: %w", err)
	}
	p.session = session
	return session, nil
}

func (p *mcpProvider) degrade(msg string) Pack {
	note := p.name + ": " + p.redact(msg)
	p.log.Debug("mcp context provider degraded", "provider", p.name, "note", note)
	return Pack{
		Freshness: FreshnessUnknown,
		Providers: []string{p.name},
		Notes:     []string{note},
	}
}

func (p *mcpProvider) redact(s string) string {
	out := s
	for _, secret := range p.secrets {
		if secret != "" && strings.Contains(out, secret) {
			out = strings.ReplaceAll(out, secret, "[redacted]")
		}
	}
	return out
}

func isBrokenSession(err error) bool {
	return errors.Is(err, mcp.ErrConnectionClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed)
}

func argsFrom(req Request) map[string]any {
	args := map[string]any{}
	if req.BudgetTokens > 0 {
		args["budget_tokens"] = req.BudgetTokens
	}
	if req.Path != "" {
		args["include_paths"] = []string{req.Path}
		args["path"] = req.Path
	}
	if req.Symbol != "" {
		args["symbol"] = req.Symbol
		args["task"] = req.Symbol
	} else if req.Path != "" {
		args["task"] = req.Path
	}
	if req.RepoRoot != "" {
		args["repo_path"] = req.RepoRoot
	}
	if req.StartLine > 0 {
		args["start_line"] = req.StartLine
	}
	if req.EndLine > 0 {
		args["end_line"] = req.EndLine
	}
	return args
}

func toolErrorText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok && tc.Text != "" {
			return tc.Text
		}
	}
	if err := res.GetError(); err != nil {
		return err.Error()
	}
	return ""
}
