package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidateDoesNotRequireGitLabToken(t *testing.T) {
	cfg := &Config{
		GitLab: GitLab{URL: "https://gitlab.example.com"},
		LLM:    LLM{BaseURL: "http://127.0.0.1:8000/v1", Timeout: Duration(120 * time.Second), StructuredOutput: StructuredOutputJSONSchema},
		Review: Review{MinConfidence: 0.6, FailOn: "critical"},
		Store:  Store{Path: ".crev/state.db"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate without token: %v", err)
	}
}

func TestLLMAPIKeyReadsNamedEnv(t *testing.T) {
	cfg := &Config{
		GitLab: GitLab{URL: "https://gitlab.example.com"},
		LLM:    LLM{BaseURL: "http://127.0.0.1:8000/v1", APIKeyEnv: "MY_LLM_KEY"},
	}
	got := cfg.LLMAPIKey(func(key string) string {
		if key == "MY_LLM_KEY" {
			return "secret-key"
		}
		return ""
	})
	if got != "secret-key" {
		t.Errorf("LLMAPIKey = %q", got)
	}
}

func TestGitLabStructHasNoLiteralTokenField(t *testing.T) {
	typ := reflect.TypeOf(GitLab{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		yamlTag := f.Tag.Get("yaml")
		name, _, _ := strings.Cut(yamlTag, ",")
		if f.Name == "Token" || name == "token" {
			t.Fatalf("GitLab must not have a literal token field, found %s yaml:%q", f.Name, yamlTag)
		}
	}
}

func TestLLMStructHasNoLiteralAPIKeyField(t *testing.T) {
	typ := reflect.TypeOf(LLM{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		yamlTag := f.Tag.Get("yaml")
		name, _, _ := strings.Cut(yamlTag, ",")
		if f.Name == "APIKey" || name == "api_key" {
			t.Fatalf("LLM must not have a literal api_key field, found %s yaml:%q", f.Name, yamlTag)
		}
	}
}
