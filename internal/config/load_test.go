package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "crev.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

const minimalYAML = `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
`

func TestLoadMinimalYAMLAppliesDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GitLab.URL != "https://gitlab.example.com" {
		t.Errorf("gitlab.url = %q", cfg.GitLab.URL)
	}
	if cfg.LLM.BaseURL != "http://127.0.0.1:8000/v1" {
		t.Errorf("llm.base_url = %q", cfg.LLM.BaseURL)
	}
	if cfg.GitLab.TokenEnv != "CREV_GITLAB_TOKEN" {
		t.Errorf("gitlab.token_env default = %q", cfg.GitLab.TokenEnv)
	}
	if time.Duration(cfg.GitLab.Timeout) != 30*time.Second {
		t.Errorf("gitlab.timeout default = %s", time.Duration(cfg.GitLab.Timeout))
	}
	if cfg.LLM.APIKeyEnv != "CREV_LLM_API_KEY" {
		t.Errorf("llm.api_key_env default = %q", cfg.LLM.APIKeyEnv)
	}
	if time.Duration(cfg.LLM.Timeout) != 120*time.Second {
		t.Errorf("llm.timeout default = %s", time.Duration(cfg.LLM.Timeout))
	}
	if cfg.LLM.StructuredOutput != StructuredOutputJSONSchema {
		t.Errorf("llm.structured_output default = %q", cfg.LLM.StructuredOutput)
	}
	if cfg.LLM.MaxRetries != 2 {
		t.Errorf("llm.max_retries default = %d", cfg.LLM.MaxRetries)
	}
	if cfg.Context.MaxTokens != 6000 {
		t.Errorf("context.max_tokens default = %d", cfg.Context.MaxTokens)
	}
	if cfg.Review.MaxFindingsPerFile != 5 {
		t.Errorf("review.max_findings_per_file default = %d", cfg.Review.MaxFindingsPerFile)
	}
	if cfg.Review.MaxFindingsTotal != 25 {
		t.Errorf("review.max_findings_total default = %d", cfg.Review.MaxFindingsTotal)
	}
	if cfg.Review.MinConfidence != 0.6 {
		t.Errorf("review.min_confidence default = %v", cfg.Review.MinConfidence)
	}
	if cfg.Review.FailOn != "critical" {
		t.Errorf("review.fail_on default = %q", cfg.Review.FailOn)
	}
	if !cfg.Review.CriticEnabled {
		t.Error("review.critic_enabled default = false")
	}
	if cfg.Review.MaxFilesReviewed != 50 {
		t.Errorf("review.max_files_reviewed default = %d", cfg.Review.MaxFilesReviewed)
	}
	if cfg.Review.MaxHunkLines != 400 {
		t.Errorf("review.max_hunk_lines default = %d", cfg.Review.MaxHunkLines)
	}
	wantPasses := []string{"correctness", "concurrency", "memory", "error_handling", "security", "api_contract", "resource", "performance"}
	if !reflect.DeepEqual(cfg.Review.Passes, wantPasses) {
		t.Errorf("review.passes default = %#v", cfg.Review.Passes)
	}
	if cfg.Publish.Artifacts.Dir != "." {
		t.Errorf("publish.artifacts.dir default = %q", cfg.Publish.Artifacts.Dir)
	}
	if cfg.Publish.Artifacts.CodeQuality != "gl-code-quality-report.json" {
		t.Errorf("publish.artifacts.codequality default = %q", cfg.Publish.Artifacts.CodeQuality)
	}
	if cfg.Publish.Artifacts.SAST != "gl-crev-sast-report.json" {
		t.Errorf("publish.artifacts.sast default = %q", cfg.Publish.Artifacts.SAST)
	}
	if cfg.Publish.Artifacts.Markdown != "crev-report.md" {
		t.Errorf("publish.artifacts.markdown default = %q", cfg.Publish.Artifacts.Markdown)
	}
	if cfg.Publish.Artifacts.SASTSchemaVersion != "15.2.1" {
		t.Errorf("publish.artifacts.sast_schema_version default = %q", cfg.Publish.Artifacts.SASTSchemaVersion)
	}
	if cfg.Store.Path != ".crev/state.db" {
		t.Errorf("store.path default = %q", cfg.Store.Path)
	}
	if cfg.Log.Level != "info" {
		t.Errorf("log.level default = %q", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" {
		t.Errorf("log.format default = %q", cfg.Log.Format)
	}
}

func TestLoadMissingFileErrorContainsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not mention path %q", err, path)
	}
}

func TestLoadMalformedYAML(t *testing.T) {
	path := writeConfig(t, "gitlab: [")
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for malformed YAML")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not mention path %q", err, path)
	}
}

func TestLoadTimeoutDuration(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
  timeout: 45s
llm:
  base_url: http://127.0.0.1:8000/v1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if time.Duration(cfg.GitLab.Timeout) != 45*time.Second {
		t.Errorf("timeout = %s, want 45s", time.Duration(cfg.GitLab.Timeout))
	}
}

func TestLoadInvalidTimeoutDuration(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
  timeout: banana
llm:
  base_url: http://127.0.0.1:8000/v1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for timeout: banana")
	}
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name: "relative gitlab.url",
			yaml: `
gitlab:
  url: /gitlab
llm:
  base_url: http://127.0.0.1:8000/v1
`,
			wantSub: "gitlab.url",
		},
		{
			name: "non-http gitlab.url",
			yaml: `
gitlab:
  url: ftp://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
`,
			wantSub: "gitlab.url",
		},
		{
			name: "empty llm.base_url",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: ""
`,
			wantSub: "llm.base_url",
		},
		{
			name: "min_confidence below range",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
review:
  min_confidence: -0.1
`,
			wantSub: "review.min_confidence",
		},
		{
			name: "min_confidence above range",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
review:
  min_confidence: 1.1
`,
			wantSub: "review.min_confidence",
		},
		{
			name: "unknown fail_on",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
review:
  fail_on: banana
`,
			wantSub: "review.fail_on",
		},
		{
			name: "unknown structured_output",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  structured_output: xml
`,
			wantSub: "llm.structured_output",
		},
		{
			name: "empty analyzer name",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
analyzers:
  - name: ""
    command: cppcheck
`,
			wantSub: "analyzers",
		},
		{
			name: "empty analyzer command",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
analyzers:
  - name: cppcheck
    command: ""
`,
			wantSub: "analyzers",
		},
		{
			name: "duplicate analyzer names",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
analyzers:
  - name: ruff
    command: ruff
  - name: ruff
    command: ruff
`,
			wantSub: "analyzers",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.yaml)
			_, err := Load(path)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("error %q does not name %q", err, tt.wantSub)
			}
		})
	}
}

func TestLoadWithEnvOverrides(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	env := map[string]string{
		"CREV_GITLAB_URL":            "https://override.example.com",
		"CREV_LLM_BASE_URL":          "http://10.0.0.1:9000/v1",
		"CREV_REVIEW_MIN_CONFIDENCE": "0.8",
		"CREV_DRY_RUN":               "true",
		"CREV_STORE_PATH":            "/tmp/crev.db",
	}
	cfg, err := LoadWithEnv(path, func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("LoadWithEnv: %v", err)
	}
	if cfg.GitLab.URL != "https://override.example.com" {
		t.Errorf("gitlab.url = %q", cfg.GitLab.URL)
	}
	if cfg.LLM.BaseURL != "http://10.0.0.1:9000/v1" {
		t.Errorf("llm.base_url = %q", cfg.LLM.BaseURL)
	}
	if cfg.Review.MinConfidence != 0.8 {
		t.Errorf("review.min_confidence = %v", cfg.Review.MinConfidence)
	}
	if !cfg.Publish.DryRun {
		t.Error("publish.dry_run = false")
	}
	if cfg.Store.Path != "/tmp/crev.db" {
		t.Errorf("store.path = %q", cfg.Store.Path)
	}
}

func TestLoadWithEnvInvalidMinConfidence(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	_, err := LoadWithEnv(path, func(key string) string {
		if key == "CREV_REVIEW_MIN_CONFIDENCE" {
			return "not-a-float"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected error for non-float CREV_REVIEW_MIN_CONFIDENCE")
	}
}

func TestLoadWithEnvInvalidDryRun(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	_, err := LoadWithEnv(path, func(key string) string {
		if key == "CREV_DRY_RUN" {
			return "not-a-bool"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected error for non-bool CREV_DRY_RUN")
	}
}

func TestGitLabTokenReadsNamedEnv(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
  token_env: MY_GITLAB_TOKEN
llm:
  base_url: http://127.0.0.1:8000/v1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.GitLabToken(func(key string) string {
		if key == "MY_GITLAB_TOKEN" {
			return "secret-token"
		}
		return ""
	})
	if got != "secret-token" {
		t.Errorf("GitLabToken = %q", got)
	}
}

func TestLoadReferenceConfigValidates(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "crev.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load reference config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate reference config: %v", err)
	}
}

func TestLoadHonoursExplicitCriticDisabled(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  critic_enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.CriticEnabled {
		t.Fatal("review.critic_enabled: false must stay false")
	}
}

func TestLoadHonoursExplicitMinConfidenceZero(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  min_confidence: 0
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.MinConfidence != 0 {
		t.Errorf("review.min_confidence = %v, want 0", cfg.Review.MinConfidence)
	}
}

func TestLoadHonoursExplicitMaxRetriesZero(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  max_retries: 0
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.MaxRetries != 0 {
		t.Errorf("llm.max_retries = %d, want 0", cfg.LLM.MaxRetries)
	}
}

func TestLoadOmittingZerosKeepsDocumentedDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Review.CriticEnabled {
		t.Error("omitted critic_enabled, want default true")
	}
	if cfg.Review.MinConfidence != 0.6 {
		t.Errorf("omitted min_confidence = %v, want 0.6", cfg.Review.MinConfidence)
	}
	if cfg.LLM.MaxRetries != 2 {
		t.Errorf("omitted max_retries = %d, want 2", cfg.LLM.MaxRetries)
	}
}

func TestLoadReviewPassesReplacesDefaultSlice(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  passes: [correctness]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"correctness"}
	if !reflect.DeepEqual(cfg.Review.Passes, want) {
		t.Errorf("review.passes = %#v, want exactly %#v (yaml.v3 must replace, not append)", cfg.Review.Passes, want)
	}
}

func TestDefaultValidateRequiresOperatorFields(t *testing.T) {
	// Default() fills every product default. Validate requires llm.base_url
	// (the LLM endpoint cannot be guessed). gitlab.url is required only
	// for --mr via RequireGitLabURL, so a local --diff YAML may omit it.
	cfg := Default()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Default() must not pass Validate without llm.base_url")
	}
	if !strings.Contains(err.Error(), "llm.base_url") {
		t.Fatalf("missing operator field should be llm.base_url, got %v", err)
	}

	cfg.LLM.BaseURL = "http://127.0.0.1:8000/v1"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default() plus llm.base_url should Validate without gitlab.url: %v", err)
	}

	if err := cfg.RequireGitLabURL(); err == nil {
		t.Fatal("RequireGitLabURL must fail when gitlab.url is empty")
	}

	cfg.GitLab.URL = "https://gitlab.example.com"
	if err := cfg.RequireGitLabURL(); err != nil {
		t.Fatalf("RequireGitLabURL with a URL: %v", err)
	}
}

func TestLoadYAMLWithoutGitLabURL(t *testing.T) {
	path := writeConfig(t, `
llm:
  base_url: http://127.0.0.1:8000/v1
store:
  enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load without gitlab.url: %v", err)
	}
	if cfg.GitLab.URL != "" {
		t.Errorf("gitlab.url = %q, want empty", cfg.GitLab.URL)
	}
}

func TestValidateRejectsEmptyProviderName(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: builtin
      name: ""
      enabled: true
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "name") {
		t.Errorf("error %q does not name the empty name field", err)
	}
}

func TestValidateRejectsMCPProviderWithoutCommand(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: mcp
      name: codecortex
      command: ""
      enabled: false
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "command") {
		t.Errorf("error %q does not name command", err)
	}
}

func TestValidateRejectsMappingToToolNotOnAllowlist(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      tools: ["get_patch_context"]
      mapping:
        definitions: get_patch_context
        callers: find_all_usages
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "find_all_usages") {
		t.Errorf("error %q does not name the unallowlisted tool", err)
	}
	if !strings.Contains(msg, "callers") {
		t.Errorf("error %q does not name the kind callers", err)
	}
}

func TestValidateRejectsExplicitNonPositiveProviderTimeouts(t *testing.T) {
	tests := []struct {
		name    string
		snippet string
		want    string
	}{
		{
			name:    "timeout negative",
			snippet: "timeout: -1s",
			want:    "timeout",
		},
		{
			name:    "startup_timeout zero",
			snippet: "startup_timeout: 0s",
			want:    "startup_timeout",
		},
		{
			name:    "call_timeout zero",
			snippet: "call_timeout: 0s",
			want:    "call_timeout",
		},
		{
			name:    "startup_timeout negative",
			snippet: "startup_timeout: -1s",
			want:    "startup_timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      `+tt.snippet+`
`)
			_, err := Load(path)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not name %q", err, tt.want)
			}
		})
	}
}

func TestLoadMCPProviderFields(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      args: ["mcp", "start"]
      cwd: /tmp/repo
      env:
        CORTEX_TOKEN: secret-from-yaml
      tools: ["get_patch_context", "get_api_contract"]
      timeout: 60s
      startup_timeout: 15s
      call_timeout: 30s
      mapping:
        definitions: get_patch_context
        api_contract: get_api_contract
      enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Context.Providers) != 1 {
		t.Fatalf("providers = %d, want 1", len(cfg.Context.Providers))
	}
	p := cfg.Context.Providers[0]
	if p.Type != "mcp" || p.Name != "codecortex" || p.Command != "cortex" {
		t.Errorf("identity type=%q name=%q command=%q", p.Type, p.Name, p.Command)
	}
	if !reflect.DeepEqual(p.Args, []string{"mcp", "start"}) {
		t.Errorf("args = %#v", p.Args)
	}
	if p.WorkDir != "/tmp/repo" {
		t.Errorf("cwd = %q", p.WorkDir)
	}
	if p.Env["CORTEX_TOKEN"] != "secret-from-yaml" {
		t.Errorf("env = %#v", p.Env)
	}
	if !reflect.DeepEqual(p.Tools, []string{"get_patch_context", "get_api_contract"}) {
		t.Errorf("tools = %#v", p.Tools)
	}
	if time.Duration(p.Timeout) != 60*time.Second {
		t.Errorf("timeout = %s", time.Duration(p.Timeout))
	}
	if p.StartupTimeout == nil || time.Duration(*p.StartupTimeout) != 15*time.Second {
		t.Errorf("startup_timeout = %v", p.StartupTimeout)
	}
	if p.CallTimeout == nil || time.Duration(*p.CallTimeout) != 30*time.Second {
		t.Errorf("call_timeout = %v", p.CallTimeout)
	}
	if p.Mapping["definitions"] != "get_patch_context" || p.Mapping["api_contract"] != "get_api_contract" {
		t.Errorf("mapping = %#v", p.Mapping)
	}
	if p.Enabled {
		t.Error("enabled = true, want false")
	}
}

func TestLoadOmitsProviderTimeoutPointers(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      timeout: 45s
      enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := cfg.Context.Providers[0]
	if p.StartupTimeout != nil {
		t.Errorf("omitted startup_timeout = %v, want nil", *p.StartupTimeout)
	}
	if p.CallTimeout != nil {
		t.Errorf("omitted call_timeout = %v, want nil", *p.CallTimeout)
	}
	if time.Duration(p.Timeout) != 45*time.Second {
		t.Errorf("timeout = %s, want 45s", time.Duration(p.Timeout))
	}
}
