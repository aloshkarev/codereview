package gitlab

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
)

const testToken = "glpat-super-secret-test-token-do-not-leak"

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "..", "test", "testdata", "gitlab", name)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read testdata %s: %v", name, err)
	}
	return b
}

func newTestClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c, err := New(config.GitLab{
		URL:     srv.URL,
		Timeout: config.Duration(5 * time.Second),
	}, testToken)
	fatalErr(t, "New", err)
	return c
}

func tokenIn(err error) bool {
	return err != nil && strings.Contains(err.Error(), testToken)
}

func fatalErr(t *testing.T, op string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if tokenIn(err) {
		t.Fatalf("%s failed and leaked the GitLab token", op)
	}
	t.Fatalf("%s: %v", op, err)
}

func assertNoToken(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	// Do not print err: a leaked token in the failure text is itself an incident.
	if tokenIn(err) {
		t.Error("error leaked the GitLab token")
	}
}

func TestNewRejectsEmptyURL(t *testing.T) {
	_, err := New(config.GitLab{Timeout: config.Duration(time.Second)}, testToken)
	assertNoToken(t, err)
}

func TestNewRejectsEmptyToken(t *testing.T) {
	_, err := New(config.GitLab{URL: "https://gitlab.example.com", Timeout: config.Duration(time.Second)}, "")
	if err == nil {
		t.Fatal("expected error for empty token")
	}
}

func TestInstanceVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/version" && !strings.HasSuffix(r.URL.EscapedPath(), "/version") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(testdata(t, "version.json"))
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	if c.Raw() == nil {
		t.Fatal("Raw() = nil")
	}
	version, revision, err := c.InstanceVersion(context.Background())
	fatalErr(t, "InstanceVersion", err)
	if version != "18.2.1-ee" {
		t.Errorf("version = %q, want 18.2.1-ee", version)
	}
	if revision != "abc1234" {
		t.Errorf("revision = %q, want abc1234", revision)
	}
}

func TestInstanceVersionUnauthorizedRedactsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"401 Unauthorized"}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, _, err := c.InstanceVersion(context.Background())
	assertNoToken(t, err)
}

func TestInstanceVersionUnauthorizedBodyDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		// Some GitLab error bodies echo request metadata; ensure we still redact.
		_, _ = io.WriteString(w, `{"message":"invalid token `+testToken+`"}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv)
	_, _, err := c.InstanceVersion(context.Background())
	assertNoToken(t, err)
}

func mustJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("json: %v", err)
	}
	return m
}
