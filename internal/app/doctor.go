package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

const doctorHTTPTimeout = 3 * time.Second

// Doctor probes the configured environment. A missing optional analyzer or
// MCP binary is a skip, not a pass and not a required failure. LLM, GitLab
// token, store (when enabled) and tree-sitter are required.
func Doctor(ctx context.Context, cfg *config.Config, log *slog.Logger) DoctorResult {
	if log == nil {
		log = slog.Default()
	}
	if err := ctx.Err(); err != nil {
		return DoctorResult{Checks: []Check{{Name: "context", Detail: err.Error()}}}
	}
	if cfg == nil {
		return DoctorResult{Checks: []Check{{Name: "config", Detail: "no configuration loaded"}}}
	}

	var checks []Check
	checks = append(checks, Check{Name: "config", OK: true, Detail: "loaded"})
	for _, a := range cfg.Analyzers {
		checks = append(checks, checkAnalyzer(ctx, a))
	}
	checks = append(checks, checkLLM(ctx, cfg))
	tok, api := checkGitLab(ctx, cfg)
	checks = append(checks, tok, api)
	checks = append(checks, checkStore(ctx, cfg)...)
	checks = append(checks, checkTreeSitter())
	for _, p := range cfg.Context.Providers {
		if !p.Enabled || p.Type != "mcp" {
			continue
		}
		checks = append(checks, checkMCP(p))
	}

	ok := true
	for _, c := range checks {
		if !c.Skipped && !c.OK {
			ok = false
			break
		}
	}
	return DoctorResult{Checks: checks, OK: ok}
}

func checkAnalyzer(ctx context.Context, a config.Analyzer) Check {
	name := "analyzer:" + a.Name
	if isClippyAnalyzer(a) {
		return checkClippy(ctx, name, a)
	}
	path, err := exec.LookPath(a.Command)
	if err == nil {
		return Check{Name: name, OK: true, Detail: "present at " + path}
	}
	detail := fmt.Sprintf("binary %q not found", a.Command)
	if a.Optional {
		return Check{Name: name, OK: true, Skipped: true, Detail: detail}
	}
	return Check{Name: name, Detail: detail}
}

func isClippyAnalyzer(a config.Analyzer) bool {
	if a.Name == "clippy" {
		return true
	}
	return a.Command == "cargo" && len(a.Args) > 0 && a.Args[0] == "clippy"
}

// checkClippy probes the clippy component, not merely cargo. LookPath("cargo")
// is the same class of lie as treating `go` as `go vet`.
func checkClippy(ctx context.Context, name string, a config.Analyzer) Check {
	if path, err := exec.LookPath("clippy-driver"); err == nil {
		return Check{Name: name, OK: true, Detail: "present at " + path}
	}
	cargo, err := exec.LookPath("cargo")
	if err != nil {
		detail := `binary "cargo" not found`
		if a.Optional {
			return Check{Name: name, OK: true, Skipped: true, Detail: detail}
		}
		return Check{Name: name, Detail: detail}
	}
	probeCtx, cancel := context.WithTimeout(ctx, doctorHTTPTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, cargo, "clippy", "-V")
	if err := cmd.Run(); err != nil {
		detail := "cargo clippy -V failed (clippy component missing?)"
		if a.Optional {
			return Check{Name: name, OK: true, Skipped: true, Detail: detail}
		}
		return Check{Name: name, Detail: detail}
	}
	return Check{Name: name, OK: true, Detail: "present at " + cargo + " (cargo clippy)"}
}

func checkLLM(ctx context.Context, cfg *config.Config) Check {
	base := strings.TrimRight(cfg.LLM.BaseURL, "/")
	url := base + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Check{Name: "llm", Detail: "invalid endpoint"}
	}
	if key := cfg.LLMAPIKey(os.Getenv); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{Timeout: doctorHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return Check{Name: "llm", Detail: redactSecrets(err.Error(), cfg)}
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return Check{Name: "llm", OK: true, Detail: fmt.Sprintf("reachable (HTTP %d)", resp.StatusCode)}
	}
	return Check{Name: "llm", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}
}

func checkGitLab(ctx context.Context, cfg *config.Config) (tokenCheck, apiCheck Check) {
	tokenCheck = Check{Name: "gitlab.token"}
	apiCheck = Check{Name: "gitlab.api", Skipped: true, OK: true, Detail: "skipped: no token"}
	token := cfg.GitLabToken(os.Getenv)
	if token == "" {
		tokenCheck.Detail = cfg.GitLab.TokenEnv + " is not set"
		return tokenCheck, apiCheck
	}
	tokenCheck.OK = true
	tokenCheck.Detail = cfg.GitLab.TokenEnv + " is set"
	cl, err := gitlab.New(cfg.GitLab, token)
	if err != nil {
		apiCheck = Check{Name: "gitlab.api", Detail: redactSecrets(err.Error(), cfg)}
		return tokenCheck, apiCheck
	}
	probeCtx, cancel := context.WithTimeout(ctx, doctorHTTPTimeout)
	defer cancel()
	ver, rev, err := cl.InstanceVersion(probeCtx)
	if err != nil {
		apiCheck = Check{Name: "gitlab.api", Detail: redactSecrets(err.Error(), cfg)}
		return tokenCheck, apiCheck
	}
	if !gitlab.SupportsMergeRequestDiffs(ver) {
		apiCheck = Check{
			Name:   "gitlab.api",
			Detail: fmt.Sprintf("version %s is older than 15.7; crev ingest requires GET .../merge_requests/:iid/diffs", ver),
		}
		return tokenCheck, apiCheck
	}
	apiCheck = Check{Name: "gitlab.api", OK: true, Detail: "version " + ver + " (" + rev + ")"}
	return tokenCheck, apiCheck
}

func checkStore(ctx context.Context, cfg *config.Config) []Check {
	c := Check{Name: "store"}
	if !cfg.Store.EnabledStore() {
		c.OK = true
		c.Skipped = true
		c.Detail = "disabled"
		return []Check{c}
	}
	path := cfg.Store.Path
	if path == "" {
		c.Detail = "path is empty"
		return []Check{c}
	}
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.Detail = redactSecrets(err.Error(), cfg)
		return []Check{c}
	}
	f, err := os.CreateTemp(dir, "crev-doctor-*")
	if err != nil {
		c.Detail = redactSecrets(err.Error(), cfg)
		return []Check{c}
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	c.OK = true
	c.Detail = "writable " + path
	return append([]Check{c}, checkStoreInventory(ctx, cfg, path)...)
}

func checkStoreInventory(ctx context.Context, cfg *config.Config, path string) []Check {
	legacy := Check{Name: "store.legacy_tombstones", OK: true, Skipped: true, Detail: "no database yet"}
	stale := Check{Name: "store.stale_open", OK: true, Skipped: true, Detail: "no database yet"}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return []Check{legacy, stale}
		}
		legacy.Skipped = false
		legacy.OK = false
		legacy.Detail = redactSecrets(err.Error(), cfg)
		stale.Skipped = false
		stale.OK = false
		stale.Detail = redactSecrets(err.Error(), cfg)
		return []Check{legacy, stale}
	}
	st, err := store.OpenConfig(cfg.Store)
	if err != nil {
		legacy.Skipped = false
		legacy.OK = false
		legacy.Detail = redactSecrets(err.Error(), cfg)
		stale.Skipped = false
		stale.OK = false
		stale.Detail = redactSecrets(err.Error(), cfg)
		return []Check{legacy, stale}
	}
	defer func() { _ = st.Close() }()
	n, err := st.CountLegacyTombstones(ctx)
	legacy.Skipped = false
	if err != nil {
		legacy.OK = false
		legacy.Detail = redactSecrets(err.Error(), cfg)
	} else {
		legacy.OK = true
		if n == 0 {
			legacy.Detail = "0 pre-v3 tombstones"
		} else {
			legacy.Detail = fmt.Sprintf("%d pre-v3 tombstone(s) apply recover-only to unknown fingerprints until reopen or one DecideAndClaim records a list; SELECT project_path, mr_iid FROM merge_requests WHERE findings_pruned = 1 AND pruned_fingerprints_recorded = 0", n)
		}
	}
	cutoff := time.Now().Add(-cfg.Store.PruneOpenAge())
	openN, err := st.CountStaleOpen(ctx, cutoff)
	stale.Skipped = false
	if err != nil {
		stale.OK = false
		stale.Detail = redactSecrets(err.Error(), cfg)
	} else {
		stale.OK = true
		stale.Detail = fmt.Sprintf("%d stale-open merge request(s) older than prune.max_open_age; prune keeps their published rows unless GitLab returns 200 closed/merged or a close webhook arrives — a revoked token cannot bound that growth", openN)
	}
	return []Check{legacy, stale}
}

func checkTreeSitter() Check {
	c := Check{Name: "tree-sitter"}
	p := lang.NewParser()
	defer p.Close()
	src := []byte("package p\n\nfunc Hello() {}\n")
	defs, err := p.Definitions(model.LangGo, "p.go", src)
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	if len(defs) == 0 {
		c.Detail = "parse returned no definitions"
		return c
	}
	c.OK = true
	c.Detail = fmt.Sprintf("parsed go (%d defs)", len(defs))
	return c
}

func checkMCP(p config.ContextProvider) Check {
	name := "mcp:" + p.Name
	if p.Command == "" {
		return Check{Name: name, OK: true, Skipped: true, Detail: "no command"}
	}
	path, err := exec.LookPath(p.Command)
	if err != nil {
		return Check{Name: name, OK: true, Skipped: true, Detail: fmt.Sprintf("binary %q not found", p.Command)}
	}
	return Check{Name: name, OK: true, Detail: "present at " + path}
}

func redactSecrets(s string, cfg *config.Config) string {
	if cfg == nil {
		return s
	}
	for _, secret := range []string{cfg.GitLabToken(os.Getenv), cfg.LLMAPIKey(os.Getenv)} {
		if secret != "" && strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}
