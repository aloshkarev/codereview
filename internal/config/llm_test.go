package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadLLMNewFieldsAndDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.DefaultRole != "review" {
		t.Errorf("default_role = %q, want review", cfg.LLM.DefaultRole)
	}
	if cfg.LLM.InitialBackoff != nil {
		t.Errorf("omitted initial_backoff = %v, want nil", *cfg.LLM.InitialBackoff)
	}
	if cfg.LLM.MaxBackoff != nil {
		t.Errorf("omitted max_backoff = %v, want nil", *cfg.LLM.MaxBackoff)
	}
	if cfg.LLM.SchemaRetries != nil {
		t.Errorf("omitted schema_retries = %v, want nil", *cfg.LLM.SchemaRetries)
	}
	if cfg.LLM.Roles["review"].Model == "" {
		t.Fatal("Default() must populate roles.review.model")
	}
	if cfg.LLM.Roles["triage"].Temperature != 0 {
		t.Errorf("default triage temperature = %v, want 0", cfg.LLM.Roles["triage"].Temperature)
	}
	if cfg.LLM.Roles["review"].Seed == nil || *cfg.LLM.Roles["review"].Seed != 1 {
		t.Errorf("default review seed = %v, want 1", cfg.LLM.Roles["review"].Seed)
	}
	if _, ok := cfg.LLM.Roles["architecture"]; !ok {
		t.Error("Default() must populate roles.architecture")
	}
}

func TestLoadLLMRetryPointers(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  default_role: critic
  initial_backoff: 250ms
  max_backoff: 4s
  schema_retries: 2
  roles:
    critic:
      model: critic-model
      temperature: 0
      max_tokens: 512
      seed: 7
      top_p: 0.9
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.DefaultRole != "critic" {
		t.Errorf("default_role = %q", cfg.LLM.DefaultRole)
	}
	if cfg.LLM.InitialBackoff == nil || time.Duration(*cfg.LLM.InitialBackoff) != 250*time.Millisecond {
		t.Errorf("initial_backoff = %v", cfg.LLM.InitialBackoff)
	}
	if cfg.LLM.MaxBackoff == nil || time.Duration(*cfg.LLM.MaxBackoff) != 4*time.Second {
		t.Errorf("max_backoff = %v", cfg.LLM.MaxBackoff)
	}
	if cfg.LLM.SchemaRetries == nil || *cfg.LLM.SchemaRetries != 2 {
		t.Errorf("schema_retries = %v", cfg.LLM.SchemaRetries)
	}
	r := cfg.LLM.Roles["critic"]
	if r.Model != "critic-model" {
		t.Errorf("model = %q", r.Model)
	}
	if r.TopP == nil || *r.TopP != 0.9 {
		t.Errorf("top_p = %v", r.TopP)
	}
	if r.Seed == nil || *r.Seed != 7 {
		t.Errorf("seed = %v", r.Seed)
	}
	if cfg.LLM.Roles["review"].Model == "" {
		t.Error("omitted review role should keep Default() overlay, not be deleted")
	}
}

func TestValidateRejectsLLM(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name: "unparseable base_url",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: "://not a url"
`,
			wantSub: "llm.base_url",
		},
		{
			name: "relative base_url",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: /v1
`,
			wantSub: "llm.base_url",
		},
		{
			name: "empty role model",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  roles:
    review:
      model: ""
      temperature: 0
`,
			wantSub: "model",
		},
		{
			name: "negative temperature",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  roles:
    review:
      model: m
      temperature: -0.1
`,
			wantSub: "temperature",
		},
		{
			name: "temperature above 2",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  roles:
    review:
      model: m
      temperature: 2.1
`,
			wantSub: "temperature",
		},
		{
			name: "explicit zero timeout",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  timeout: 0s
`,
			wantSub: "timeout",
		},
		{
			name: "explicit zero initial_backoff",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  initial_backoff: 0s
`,
			wantSub: "initial_backoff",
		},
		{
			name: "explicit zero max_backoff",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  max_backoff: 0s
`,
			wantSub: "max_backoff",
		},
		{
			name: "explicit zero schema_retries",
			yaml: `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  schema_retries: 0
`,
			wantSub: "schema_retries",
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

func TestLoadHonoursExplicitRoleTemperatureZero(t *testing.T) {
	path := writeConfig(t, `
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
  roles:
    review:
      model: m
      temperature: 0
      max_tokens: 100
      seed: 0
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	r := cfg.LLM.Roles["review"]
	if r.Temperature != 0 {
		t.Errorf("temperature = %v, want 0", r.Temperature)
	}
	if r.Seed == nil || *r.Seed != 0 {
		t.Errorf("seed = %v, want explicit 0", r.Seed)
	}
}
