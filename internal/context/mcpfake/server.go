// Package mcpfake is an in-process MCP server for tests.
// It uses the SDK in-memory transport pair so tests never launch cortex.
package mcpfake

import (
	"context"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Call struct {
	Name      string
	Arguments map[string]any
}

type Result struct {
	Text    string
	IsError bool
}

type Server struct {
	mu      sync.Mutex
	calls   []Call
	delay   time.Duration
	results map[string]Result
	tools   []string
}

func New(tools ...string) *Server {
	if len(tools) == 0 {
		tools = []string{
			"get_patch_context",
			"get_api_contract",
			"get_impact_graph",
			"get_test_context",
		}
	}
	return &Server{
		results: make(map[string]Result),
		tools:   append([]string(nil), tools...),
	}
}

func (s *Server) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

func (s *Server) SetResult(tool, text string, isError bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[tool] = Result{Text: text, IsError: isError}
}

func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Call, len(s.calls))
	copy(out, s.calls)
	return out
}

func (s *Server) Called(name string) bool {
	for _, c := range s.Calls() {
		if c.Name == name {
			return true
		}
	}
	return false
}

// Attach connects an MCP server to one side of an in-memory transport pair
// and returns the client-side transport. cleanup closes the server session.
func (s *Server) Attach(ctx context.Context) (mcp.Transport, func(), error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcpfake", Version: "test"}, nil)
	for _, name := range s.tools {
		mcp.AddTool(srv, &mcp.Tool{Name: name}, s.handle(name))
	}
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverT, nil)
	if err != nil {
		return nil, nil, err
	}
	return clientT, func() { _ = ss.Close() }, nil
}

func (s *Server) handle(name string) func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, any, error) {
		if in == nil {
			in = map[string]any{}
		}
		s.mu.Lock()
		s.calls = append(s.calls, Call{Name: name, Arguments: in})
		delay := s.delay
		res := s.results[name]
		s.mu.Unlock()
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-timer.C:
			}
		}
		text := res.Text
		if text == "" && !res.IsError {
			text = `{"items":[]}`
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
			IsError: res.IsError,
		}, nil, nil
	}
}
