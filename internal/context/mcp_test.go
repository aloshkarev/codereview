package context

import (
	"bytes"
	gocontext "context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/context/mcpfake"
)

const secretToken = "super-secret-mcp-token"

func discardLog() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func durPtr(d time.Duration) *config.Duration {
	v := config.Duration(d)
	return &v
}

func mcpCfg() config.ContextProvider {
	return config.ContextProvider{
		Type:           "mcp",
		Name:           "codecortex",
		Command:        "cortex",
		Args:           []string{"mcp", "start"},
		Tools:          []string{"get_patch_context", "get_api_contract", "get_impact_graph", "get_test_context"},
		StartupTimeout: durPtr(2 * time.Second),
		CallTimeout:    durPtr(2 * time.Second),
		Enabled:        true,
	}
}

func attachedMCP(t *testing.T, srv *mcpfake.Server, cfg config.ContextProvider) Provider {
	t.Helper()
	ct, cleanup, err := srv.Attach(gocontext.Background())
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	p, err := NewMCP(cfg, discardLog(), WithTransport(ct))
	if err != nil {
		cleanup()
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		cleanup()
	})
	return p
}

func TestMCPToolMappingDefaults(t *testing.T) {
	if MCPToolMapping[KindDefinitions] != "get_patch_context" {
		t.Errorf("definitions -> %q, want get_patch_context", MCPToolMapping[KindDefinitions])
	}
	if MCPToolMapping[KindCallers] != "get_impact_graph" {
		t.Errorf("callers -> %q, want get_impact_graph", MCPToolMapping[KindCallers])
	}
	if MCPToolMapping[KindImpact] != "get_impact_graph" {
		t.Errorf("impact -> %q, want get_impact_graph", MCPToolMapping[KindImpact])
	}
	if MCPToolMapping[KindTests] != "get_test_context" {
		t.Errorf("tests -> %q, want get_test_context", MCPToolMapping[KindTests])
	}
	if MCPToolMapping[KindAPIContract] != "get_api_contract" {
		t.Errorf("api_contract -> %q, want get_api_contract", MCPToolMapping[KindAPIContract])
	}
}

func TestMCPFetchMapsItems(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{
		"freshness": "fresh",
		"items": [{
			"path": "foo.go",
			"start_line": 10,
			"end_line": 20,
			"symbol": "Foo",
			"content": "func Foo() {}"
		}]
	}`, false)
	p := attachedMCP(t, srv, mcpCfg())

	pack, err := p.Fetch(gocontext.Background(), Request{
		RepoRoot:     "/repo",
		Path:         "foo.go",
		Symbol:       "Foo",
		Kind:         KindDefinitions,
		BudgetTokens: 1000,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if pack.Freshness != FreshnessFresh {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessFresh)
	}
	if len(pack.Providers) != 1 || pack.Providers[0] != "codecortex" {
		t.Errorf("Providers = %#v, want [codecortex]", pack.Providers)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("Items = %#v, want 1", pack.Items)
	}
	it := pack.Items[0]
	if it.Provider != "codecortex" || it.Kind != KindDefinitions {
		t.Errorf("provider=%q kind=%q", it.Provider, it.Kind)
	}
	if it.Path != "foo.go" || it.Symbol != "Foo" || it.StartLine != 10 || it.EndLine != 20 {
		t.Errorf("item path=%q symbol=%q %d-%d", it.Path, it.Symbol, it.StartLine, it.EndLine)
	}
	if it.Content != "func Foo() {}" {
		t.Errorf("content = %q", it.Content)
	}

	calls := srv.Calls()
	if len(calls) != 1 || calls[0].Name != "get_patch_context" {
		t.Fatalf("calls = %#v, want one get_patch_context", calls)
	}
	args := calls[0].Arguments
	if got := stringSliceArg(args["include_paths"]); len(got) != 1 || got[0] != "foo.go" {
		t.Errorf("include_paths = %#v, want [foo.go]", args["include_paths"])
	}
	if !numberArgEquals(args["budget_tokens"], 1000) {
		t.Errorf("budget_tokens = %#v, want 1000", args["budget_tokens"])
	}
	if args["symbol"] != "Foo" {
		t.Errorf("symbol = %#v, want Foo", args["symbol"])
	}
	if args["repo_path"] != "/repo" {
		t.Errorf("repo_path = %#v, want /repo", args["repo_path"])
	}
	if args["task"] != "Foo" {
		t.Errorf("task = %#v, want Foo", args["task"])
	}
}

func TestMCPFetchCamelCaseAndSnippetKeys(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_api_contract", `{
		"items": [{
			"path": "api.go",
			"startLine": 3,
			"endLine": 8,
			"symbol": "Serve",
			"snippet": "func Serve() {}"
		}]
	}`, false)
	cfg := mcpCfg()
	p := attachedMCP(t, srv, cfg)

	pack, err := p.Fetch(gocontext.Background(), Request{
		Path:   "api.go",
		Symbol: "Serve",
		Kind:   KindAPIContract,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("Items = %#v, want 1", pack.Items)
	}
	it := pack.Items[0]
	if it.Path != "api.go" || it.StartLine != 3 || it.EndLine != 8 || it.Content != "func Serve() {}" {
		t.Errorf("item = %+v", it)
	}
}

func TestMCPAllowlistRefusesCall(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{"items":[{"path":"x.go","content":"secret"}]}`, false)
	cfg := mcpCfg()
	cfg.Tools = []string{"get_api_contract"}
	p := attachedMCP(t, srv, cfg)

	pack, err := p.Fetch(gocontext.Background(), Request{
		Path: "foo.go",
		Kind: KindDefinitions,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if !noteContains(pack.Notes, "get_patch_context") {
		t.Errorf("Notes = %#v, want a note naming get_patch_context", pack.Notes)
	}
	if srv.Called("get_patch_context") {
		t.Fatal("allowlisted-denied tool was called")
	}
	if n := len(srv.Calls()); n != 0 {
		t.Fatalf("server received %d calls, want 0: %#v", n, srv.Calls())
	}
}

func TestMCPStartFailureDegrades(t *testing.T) {
	cfg := mcpCfg()
	cfg.Command = "/nonexistent/crev-mcp-server-binary"
	cfg.Env = map[string]string{"CORTEX_TOKEN": secretToken}
	p, err := NewMCP(cfg, discardLog())
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "foo.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a note explaining the start failure")
	}
	assertNotesRedacted(t, pack.Notes)
}

type secretErrTransport struct{}

func (secretErrTransport) Connect(gocontext.Context) (mcp.Connection, error) {
	return nil, fmt.Errorf("handshake failed: token=%s", secretToken)
}

func TestMCPNotesRedactEnvSecrets(t *testing.T) {
	cfg := mcpCfg()
	cfg.Env = map[string]string{"CORTEX_TOKEN": secretToken}
	p, err := NewMCP(cfg, discardLog(), WithTransport(secretErrTransport{}))
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "foo.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a note")
	}
	assertNotesRedacted(t, pack.Notes)
	if !noteContains(pack.Notes, "[redacted]") {
		t.Errorf("Notes = %#v, want [redacted] in place of the secret", pack.Notes)
	}
}

func TestMCPCallTimeoutDegrades(t *testing.T) {
	srv := mcpfake.New()
	srv.SetDelay(2 * time.Second)
	srv.SetResult("get_patch_context", `{"items":[{"path":"foo.go","content":"late"}]}`, false)
	cfg := mcpCfg()
	cfg.CallTimeout = durPtr(40 * time.Millisecond)
	p := attachedMCP(t, srv, cfg)

	start := time.Now()
	pack, err := p.Fetch(gocontext.Background(), Request{Path: "foo.go", Kind: KindDefinitions})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	if elapsed > time.Second {
		t.Fatalf("Fetch took %s, want to return near the 40ms call timeout", elapsed)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a timeout note")
	}
	if noteContains(pack.Notes, "call tool") {
		t.Errorf("Notes = %#v, want a single wrap without 'call tool'", pack.Notes)
	}
}

func TestMCPCallerContextCancelled(t *testing.T) {
	srv := mcpfake.New()
	srv.SetDelay(2 * time.Second)
	srv.SetResult("get_patch_context", `{"items":[{"path":"foo.go","content":"late"}]}`, false)
	cfg := mcpCfg()
	cfg.CallTimeout = durPtr(30 * time.Second)
	p := attachedMCP(t, srv, cfg)

	ctx, cancel := gocontext.WithCancel(gocontext.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	pack, err := p.Fetch(ctx, Request{Path: "foo.go", Kind: KindDefinitions})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	if elapsed > time.Second {
		t.Fatalf("Fetch took %s after cancel, want prompt return", elapsed)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a cancellation note")
	}
}

func TestMCPToolErrorResult(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", "tool exploded", true)
	p := attachedMCP(t, srv, mcpCfg())

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "foo.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if !noteContains(pack.Notes, "get_patch_context") {
		t.Errorf("Notes = %#v, want the tool name", pack.Notes)
	}
}

func TestMCPFreshnessLabels(t *testing.T) {
	tests := []struct {
		name string
		body string
		want Freshness
	}{
		{name: "fresh", body: `{"freshness":"fresh","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessFresh},
		{name: "partial", body: `{"freshness":"partial","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessPartial},
		{name: "stale", body: `{"freshness":"stale","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessStale},
		{name: "unknown", body: `{"freshness":"unknown","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessUnknown},
		{name: "absent", body: `{"items":[{"path":"a.go","content":"x"}]}`, want: FreshnessUnknown},
		{name: "empty", body: `{"freshness":"","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessUnknown},
		{name: "garbage", body: `{"freshness":"not-a-label","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessUnknown},
		{name: "warming", body: `{"freshness":"warming","items":[{"path":"a.go","content":"x"}]}`, want: FreshnessUnknown},
		{name: "meta", body: `{"meta":{"freshness":"stale"},"items":[{"path":"a.go","content":"x"}]}`, want: FreshnessStale},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := mcpfake.New()
			srv.SetResult("get_patch_context", tt.body, false)
			p := attachedMCP(t, srv, mcpCfg())
			pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if pack.Freshness != tt.want {
				t.Errorf("Freshness = %q, want %q", pack.Freshness, tt.want)
			}
			if len(pack.Items) != 1 || pack.Items[0].Path != "a.go" {
				t.Errorf("Items = %#v, want one a.go item", pack.Items)
			}
		})
	}
}

func TestMCPFreshnessWorstOf(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{
		"freshness": "fresh",
		"meta": {"freshness": "partial"},
		"items": [
			{"path": "a.go", "content": "x", "freshness": "stale"}
		]
	}`, false)
	p := attachedMCP(t, srv, mcpCfg())

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if pack.Freshness != FreshnessStale {
		t.Errorf("Freshness = %q, want %q (worst of fresh/partial/stale)", pack.Freshness, FreshnessStale)
	}
}

func TestMCPBudgetTruncation(t *testing.T) {
	first := strings.Repeat("a", 20)
	second := strings.Repeat("b", 20)
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", fmt.Sprintf(`{
		"freshness": "fresh",
		"items": [
			{"path": "a.go", "content": %q},
			{"path": "b.go", "content": %q}
		]
	}`, first, second), false)
	p := attachedMCP(t, srv, mcpCfg())

	budget := EstimateTokens(first) + 1
	pack, err := p.Fetch(gocontext.Background(), Request{
		Path:         "a.go",
		Kind:         KindDefinitions,
		BudgetTokens: budget,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("Items = %#v, want 1 after budget", pack.Items)
	}
	if pack.Items[0].Path != "a.go" || pack.Items[0].Content != first {
		t.Errorf("kept item = %+v, want a.go with first content", pack.Items[0])
	}
	if pack.TokensEstimated != EstimateTokens(first) {
		t.Errorf("TokensEstimated = %d, want %d", pack.TokensEstimated, EstimateTokens(first))
	}
}

func TestMCPConcurrentFetch(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{"freshness":"fresh","items":[{"path":"a.go","content":"x"}]}`, false)
	p := attachedMCP(t, srv, mcpCfg())

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	packs := make(chan Pack, n)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
			if err != nil {
				errs <- err
				return
			}
			packs <- pack
		}()
	}
	wg.Wait()
	close(errs)
	close(packs)
	for err := range errs {
		t.Errorf("Fetch: %v", err)
	}
	got := 0
	for pack := range packs {
		got++
		if pack.Freshness != FreshnessFresh {
			t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessFresh)
		}
		if len(pack.Items) != 1 || pack.Items[0].Path != "a.go" {
			t.Errorf("Items = %#v", pack.Items)
		}
	}
	if got != n {
		t.Fatalf("got %d packs, want %d", got, n)
	}
}

func TestMCPCloseIdempotent(t *testing.T) {
	srv := mcpfake.New()
	ct, cleanup, err := srv.Attach(gocontext.Background())
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer cleanup()
	p, err := NewMCP(mcpCfg(), discardLog(), WithTransport(ct))
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestMCPCommandConstruction(t *testing.T) {
	cfg := config.ContextProvider{
		Command: "cortex",
		Args:    []string{"mcp", "start"},
		WorkDir: "/tmp/repo",
		Env:     map[string]string{"CORTEX_TOKEN": secretToken, "EXTRA": "1"},
	}
	cmd := mcpCommand(cfg)
	if len(cmd.Args) != 3 || cmd.Args[0] != "cortex" || cmd.Args[1] != "mcp" || cmd.Args[2] != "start" {
		t.Errorf("Args = %#v, want [cortex mcp start]", cmd.Args)
	}
	if cmd.Dir != "/tmp/repo" {
		t.Errorf("Dir = %q, want /tmp/repo", cmd.Dir)
	}
	if !envHas(cmd.Env, "CORTEX_TOKEN="+secretToken) {
		t.Error("command env missing CORTEX_TOKEN")
	}
	if !envHas(cmd.Env, "EXTRA=1") {
		t.Error("command env missing EXTRA=1")
	}
}

func TestNewMCPRejectsEmptyName(t *testing.T) {
	cfg := mcpCfg()
	cfg.Name = ""
	_, err := NewMCP(cfg, discardLog())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "name") {
		t.Errorf("error %q does not name the empty name", err)
	}
}

func TestNewMCPRejectsMappingOffAllowlist(t *testing.T) {
	cfg := mcpCfg()
	cfg.Mapping = map[string]string{string(KindCallers): "find_all_usages"}
	_, err := NewMCP(cfg, discardLog())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "find_all_usages") {
		t.Errorf("error %q does not name find_all_usages", err)
	}
}

func TestNewMCPRequiresCommandWithoutTransport(t *testing.T) {
	cfg := mcpCfg()
	cfg.Command = ""
	_, err := NewMCP(cfg, discardLog())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "command") {
		t.Errorf("error %q does not name command", err)
	}
}

func TestMCPDisabledDegrades(t *testing.T) {
	cfg := mcpCfg()
	cfg.Enabled = false
	p, err := NewMCP(cfg, discardLog())
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if !noteContains(pack.Notes, "disabled") {
		t.Errorf("Notes = %#v, want disabled", pack.Notes)
	}
}

func TestMCPUnknownPayloadShape(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `not-json and not items`, false)
	p := attachedMCP(t, srv, mcpCfg())
	pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("Items = %#v, want 1 raw item", pack.Items)
	}
	if pack.Items[0].Content != `not-json and not items` {
		t.Errorf("content = %q", pack.Items[0].Content)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a note about unrecognised shape")
	}
}

func TestNewMCPRejectsNonPositiveTimeouts(t *testing.T) {
	tests := []struct {
		name string
		cfg  func(config.ContextProvider) config.ContextProvider
		want string
	}{
		{
			name: "timeout negative",
			cfg: func(c config.ContextProvider) config.ContextProvider {
				c.Timeout = config.Duration(-time.Second)
				return c
			},
			want: "timeout",
		},
		{
			name: "startup_timeout zero",
			cfg: func(c config.ContextProvider) config.ContextProvider {
				c.StartupTimeout = durPtr(0)
				return c
			},
			want: "startup_timeout",
		},
		{
			name: "call_timeout zero",
			cfg: func(c config.ContextProvider) config.ContextProvider {
				c.CallTimeout = durPtr(0)
				return c
			},
			want: "call_timeout",
		},
		{
			name: "startup_timeout negative",
			cfg: func(c config.ContextProvider) config.ContextProvider {
				c.StartupTimeout = durPtr(-time.Second)
				return c
			},
			want: "startup_timeout",
		},
		{
			name: "call_timeout negative",
			cfg: func(c config.ContextProvider) config.ContextProvider {
				c.CallTimeout = durPtr(-time.Second)
				return c
			},
			want: "call_timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewMCP(tt.cfg(mcpCfg()), discardLog())
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not name %q", err, tt.want)
			}
		})
	}
}

const hungSleepArg = "31.987"

func TestMCPHungChildFetchReturnsNearTerminateBound(t *testing.T) {
	cfg := mcpCfg()
	cfg.Command = "sleep"
	cfg.Args = []string{hungSleepArg}
	cfg.StartupTimeout = durPtr(200 * time.Millisecond)
	cfg.CallTimeout = durPtr(2 * time.Second)
	p, err := NewMCP(cfg, discardLog())
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() {
		_ = p.Close()
		_ = exec.Command("pkill", "-f", "sleep "+hungSleepArg).Run()
	})

	ctx, cancel := gocontext.WithTimeout(gocontext.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	pack, err := p.Fetch(ctx, Request{Path: "foo.go", Kind: KindDefinitions})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fetch error = %v, want nil", err)
	}
	t.Logf("Fetch returned in %s (mcpTerminateDuration=%s)", elapsed, mcpTerminateDuration)
	if elapsed >= 4*time.Second {
		t.Fatalf("Fetch took %s, want near mcpTerminateDuration (%s), not the SDK 5s default", elapsed, mcpTerminateDuration)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Fetch took %s, want return within 2s of the 150ms caller deadline", elapsed)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if len(pack.Notes) == 0 {
		t.Fatal("want a handshake note")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		if !sleepProcAlive(hungSleepArg) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hung child still running after Fetch")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type countingTransport struct {
	mu      sync.Mutex
	n       int
	connect func(ctx gocontext.Context, n int) (mcp.Connection, error)
}

func (t *countingTransport) Connect(ctx gocontext.Context) (mcp.Connection, error) {
	t.mu.Lock()
	t.n++
	n := t.n
	fn := t.connect
	t.mu.Unlock()
	return fn(ctx, n)
}

func (t *countingTransport) connects() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

type dyingConn struct {
	inner mcp.Connection
	mu    sync.Mutex
	dead  error
}

func (c *dyingConn) Read(ctx gocontext.Context) (jsonrpc.Message, error) {
	c.mu.Lock()
	err := c.dead
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.inner.Read(ctx)
}

func (c *dyingConn) Write(ctx gocontext.Context, msg jsonrpc.Message) error {
	c.mu.Lock()
	err := c.dead
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.inner.Write(ctx, msg)
}

func (c *dyingConn) Close() error      { return c.inner.Close() }
func (c *dyingConn) SessionID() string { return c.inner.SessionID() }
func (c *dyingConn) kill(err error) {
	c.mu.Lock()
	c.dead = err
	c.mu.Unlock()
}

func TestMCPReconnectOnBrokenSession(t *testing.T) {
	srv1 := mcpfake.New()
	srv1.SetResult("get_patch_context", `{"freshness":"fresh","items":[{"path":"a.go","content":"first"}]}`, false)
	ct1, cleanup1, err := srv1.Attach(gocontext.Background())
	if err != nil {
		t.Fatalf("Attach srv1: %v", err)
	}
	defer cleanup1()

	srv2 := mcpfake.New()
	srv2.SetResult("get_patch_context", `{"freshness":"fresh","items":[{"path":"a.go","content":"second"}]}`, false)
	ct2, cleanup2, err := srv2.Attach(gocontext.Background())
	if err != nil {
		t.Fatalf("Attach srv2: %v", err)
	}
	defer cleanup2()

	var first *dyingConn
	counter := &countingTransport{
		connect: func(ctx gocontext.Context, n int) (mcp.Connection, error) {
			switch n {
			case 1:
				conn, err := ct1.Connect(ctx)
				if err != nil {
					return nil, err
				}
				first = &dyingConn{inner: conn}
				return first, nil
			case 2:
				return ct2.Connect(ctx)
			default:
				return nil, fmt.Errorf("unexpected connect %d", n)
			}
		},
	}
	p, err := NewMCP(mcpCfg(), discardLog(), WithTransport(counter))
	if err != nil {
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	pack1, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if len(pack1.Items) != 1 || pack1.Items[0].Content != "first" {
		t.Fatalf("first Items = %#v, want content first", pack1.Items)
	}
	if first == nil {
		t.Fatal("first connection was not captured")
	}
	first.kill(io.ErrClosedPipe)

	pack2, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("second Fetch error = %v, want nil", err)
	}
	if counter.connects() != 2 {
		t.Fatalf("Connect called %d times, want 2 (reconnect on the Fetch that observed the break)", counter.connects())
	}
	if !srv2.Called("get_patch_context") {
		t.Fatal("reconnect did not call the replacement server")
	}
	if len(pack2.Items) != 1 || pack2.Items[0].Content != "second" {
		t.Errorf("second Items = %#v, want content second", pack2.Items)
	}
}

func TestMCPReconnectFailureDegrades(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{"freshness":"fresh","items":[{"path":"a.go","content":"ok"}]}`, false)
	ct, cleanup, err := srv.Attach(gocontext.Background())
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	var first *dyingConn
	once := &countingTransport{
		connect: func(ctx gocontext.Context, n int) (mcp.Connection, error) {
			if n != 1 {
				return nil, fmt.Errorf("injected transport is one-shot")
			}
			conn, err := ct.Connect(ctx)
			if err != nil {
				return nil, err
			}
			first = &dyingConn{inner: conn}
			return first, nil
		},
	}
	p, err := NewMCP(mcpCfg(), discardLog(), WithTransport(once))
	if err != nil {
		cleanup()
		t.Fatalf("NewMCP: %v", err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		cleanup()
	})

	if _, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions}); err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if first == nil {
		t.Fatal("first connection was not captured")
	}
	first.kill(io.EOF)

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("second Fetch error = %v, want nil", err)
	}
	if len(pack.Items) != 0 {
		t.Errorf("Items = %#v, want none", pack.Items)
	}
	if pack.Freshness != FreshnessUnknown {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessUnknown)
	}
	if !noteContains(pack.Notes, "reconnect") {
		t.Errorf("Notes = %#v, want a reconnect note", pack.Notes)
	}
}

func TestIsBrokenSession(t *testing.T) {
	if !isBrokenSession(io.EOF) {
		t.Error("io.EOF should be a broken session")
	}
	if !isBrokenSession(io.ErrClosedPipe) {
		t.Error("io.ErrClosedPipe should be a broken session")
	}
	if !isBrokenSession(net.ErrClosed) {
		t.Error("net.ErrClosed should be a broken session")
	}
	if !isBrokenSession(mcp.ErrConnectionClosed) {
		t.Error("mcp.ErrConnectionClosed should be a broken session")
	}
	if !isBrokenSession(fmt.Errorf("calling: %w", io.EOF)) {
		t.Error("wrapped io.EOF should be a broken session")
	}
	if isBrokenSession(errors.New("deadline exceeded")) {
		t.Error("deadline exceeded should not be a broken session")
	}
}

func TestMCPItemContentRedactsEnvSecrets(t *testing.T) {
	srv := mcpfake.New()
	srv.SetResult("get_patch_context", `{"freshness":"fresh","items":[{"path":"a.go","symbol":"Tok","content":"token=`+secretToken+`"}]}`, false)
	cfg := mcpCfg()
	cfg.Env = map[string]string{"CORTEX_TOKEN": secretToken}
	p := attachedMCP(t, srv, cfg)

	pack, err := p.Fetch(gocontext.Background(), Request{Path: "a.go", Kind: KindDefinitions})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(pack.Items) != 1 {
		t.Fatalf("Items len = %d, want 1", len(pack.Items))
	}
	assertNoSecret(t, pack.Items[0].Content, "item content")
	assertNoSecret(t, pack.Items[0].Path, "item path")
	assertNoSecret(t, pack.Items[0].Symbol, "item symbol")
	if !strings.Contains(pack.Items[0].Content, "[redacted]") {
		t.Error("item content missing [redacted] placeholder")
	}
	if pack.Freshness != FreshnessFresh {
		t.Errorf("Freshness = %q, want %q", pack.Freshness, FreshnessFresh)
	}
}

func TestMCPCommandStderrRedactsEnvSecrets(t *testing.T) {
	cfg := config.ContextProvider{
		Command: "sh",
		Args:    []string{"-c", `printf '%s\n' "$CORTEX_TOKEN" >&2`},
		Env:     map[string]string{"CORTEX_TOKEN": secretToken},
	}
	cmd := mcpCommand(cfg)
	if cmd.Stderr == nil {
		t.Fatal("Stderr is nil; child would inherit the parent and leak secrets into CI logs")
	}
	rw, ok := cmd.Stderr.(*redactingWriter)
	if !ok {
		t.Fatalf("Stderr type %T, want *redactingWriter", cmd.Stderr)
	}
	var buf bytes.Buffer
	rw.w = &buf
	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v", err)
	}
	assertNoSecret(t, buf.String(), "child stderr")
	if !strings.Contains(buf.String(), "[redacted]") {
		t.Error("child stderr missing [redacted] placeholder")
	}
}

func stringSliceArg(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			s, _ := e.(string)
			out = append(out, s)
		}
		return out
	default:
		return nil
	}
}

func numberArgEquals(v any, want int) bool {
	switch n := v.(type) {
	case int:
		return n == want
	case int64:
		return n == int64(want)
	case float64:
		return n == float64(want)
	default:
		return false
	}
}

func noteContains(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func assertNotesRedacted(t *testing.T, notes []string) {
	t.Helper()
	for _, n := range notes {
		assertNoSecret(t, n, "note")
	}
}

func assertNoSecret(t *testing.T, s, what string) {
	t.Helper()
	if strings.Contains(s, secretToken) {
		t.Errorf("%s leaked secret", what)
	}
}

func sleepProcAlive(arg string) bool {
	cmd := exec.Command("pgrep", "-f", "sleep "+arg)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return len(bytes.TrimSpace(out)) > 0
}

func envHas(env []string, want string) bool {
	for _, e := range env {
		if e == want {
			return true
		}
	}
	return false
}
