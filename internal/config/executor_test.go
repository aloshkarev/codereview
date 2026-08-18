package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadOmitsExecutorUsesPointerDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Executor.MaxConcurrency != nil {
		t.Errorf("omitted max_concurrency = %v, want nil", *cfg.Review.Executor.MaxConcurrency)
	}
	if cfg.Review.Executor.PassTimeout != nil {
		t.Errorf("omitted pass_timeout = %v, want nil", *cfg.Review.Executor.PassTimeout)
	}
	if cfg.Review.Executor.Concurrency() != DefaultExecutorMaxConcurrency {
		t.Errorf("Concurrency() = %d, want %d", cfg.Review.Executor.Concurrency(), DefaultExecutorMaxConcurrency)
	}
	if cfg.Review.Executor.Timeout() != DefaultExecutorPassTimeout {
		t.Errorf("Timeout() = %s, want %s", cfg.Review.Executor.Timeout(), DefaultExecutorPassTimeout)
	}
}

func TestLoadExecutorExplicitZeroConcurrencyRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  executor:
    max_concurrency: 0
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for max_concurrency: 0")
	}
	if !strings.Contains(err.Error(), "max_concurrency") {
		t.Errorf("error %q does not name max_concurrency", err)
	}
}

func TestLoadExecutorNegativeConcurrencyRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  executor:
    max_concurrency: -1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for negative max_concurrency")
	}
	if !strings.Contains(err.Error(), "max_concurrency") {
		t.Errorf("error %q does not name max_concurrency", err)
	}
}

func TestLoadExecutorExplicitZeroTimeoutRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  executor:
    pass_timeout: 0s
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for pass_timeout: 0s")
	}
	if !strings.Contains(err.Error(), "pass_timeout") {
		t.Errorf("error %q does not name pass_timeout", err)
	}
}

func TestLoadExecutorPointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  executor:
    max_concurrency: 1
    pass_timeout: 45s
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Executor.MaxConcurrency == nil || *cfg.Review.Executor.MaxConcurrency != 1 {
		t.Errorf("max_concurrency = %v, want 1", cfg.Review.Executor.MaxConcurrency)
	}
	if cfg.Review.Executor.PassTimeout == nil || time.Duration(*cfg.Review.Executor.PassTimeout) != 45*time.Second {
		t.Errorf("pass_timeout = %v, want 45s", cfg.Review.Executor.PassTimeout)
	}
	if cfg.Review.Executor.Concurrency() != 1 {
		t.Errorf("Concurrency() = %d, want 1", cfg.Review.Executor.Concurrency())
	}
	if cfg.Review.Executor.Timeout() != 45*time.Second {
		t.Errorf("Timeout() = %s, want 45s", cfg.Review.Executor.Timeout())
	}
}
