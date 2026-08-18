package config

import (
	"strings"
	"testing"
)

func TestLoadOmitsTriageUsesPointerDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Triage.MaxPasses != nil {
		t.Errorf("omitted max_passes = %v, want nil", *cfg.Review.Triage.MaxPasses)
	}
	if cfg.Review.Triage.ConsultModel != nil {
		t.Errorf("omitted consult_model = %v, want nil", *cfg.Review.Triage.ConsultModel)
	}
	if cfg.Review.Triage.MaxConcurrency != nil {
		t.Errorf("omitted max_concurrency = %v, want nil", *cfg.Review.Triage.MaxConcurrency)
	}
	if cfg.Review.Triage.PassCap() != DefaultTriageMaxPasses {
		t.Errorf("PassCap() = %d, want %d", cfg.Review.Triage.PassCap(), DefaultTriageMaxPasses)
	}
	if !cfg.Review.Triage.ConsultEnabled() {
		t.Error("ConsultEnabled() = false, want true when omitted")
	}
	if cfg.Review.Triage.Concurrency() != DefaultTriageMaxConcurrency {
		t.Errorf("Concurrency() = %d, want %d", cfg.Review.Triage.Concurrency(), DefaultTriageMaxConcurrency)
	}
	if !cfg.Review.Triage.ClassEnabled("performance") {
		t.Error("omitted class should be enabled")
	}
}

func TestLoadTriageExplicitZeroCapRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
    max_passes: 0
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for max_passes: 0")
	}
	if !strings.Contains(err.Error(), "max_passes") {
		t.Errorf("error %q does not name max_passes", err)
	}
}

func TestLoadTriageNegativeCapRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
    max_passes: -1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for negative max_passes")
	}
	if !strings.Contains(err.Error(), "max_passes") {
		t.Errorf("error %q does not name max_passes", err)
	}
}

func TestLoadTriageExplicitZeroConcurrencyRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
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

func TestLoadTriagePointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
    max_passes: 12
    consult_model: false
    max_concurrency: 1
    classes:
      performance:
        enabled: false
      correctness:
        enabled: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Triage.MaxPasses == nil || *cfg.Review.Triage.MaxPasses != 12 {
		t.Errorf("max_passes = %v, want 12", cfg.Review.Triage.MaxPasses)
	}
	if cfg.Review.Triage.ConsultModel == nil || *cfg.Review.Triage.ConsultModel {
		t.Errorf("consult_model = %v, want explicit false", cfg.Review.Triage.ConsultModel)
	}
	if cfg.Review.Triage.MaxConcurrency == nil || *cfg.Review.Triage.MaxConcurrency != 1 {
		t.Errorf("max_concurrency = %v, want 1", cfg.Review.Triage.MaxConcurrency)
	}
	if cfg.Review.Triage.ConsultEnabled() {
		t.Error("ConsultEnabled() = true, want false")
	}
	if cfg.Review.Triage.ClassEnabled("performance") {
		t.Error("performance should be disabled")
	}
	if !cfg.Review.Triage.ClassEnabled("correctness") {
		t.Error("correctness should be enabled")
	}
	if !cfg.Review.Triage.ClassEnabled("concurrency") {
		t.Error("omitted class should stay enabled")
	}
}

func TestValidateRejectsUnknownTriageClass(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
    classes:
      not_a_class:
        enabled: false
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for unknown risk class")
	}
	if !strings.Contains(err.Error(), "not_a_class") {
		t.Errorf("error %q does not name the unknown class", err)
	}
}

func TestValidateRejectsPackIdentifierAsTriageClass(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  triage:
    classes:
      concurrency.go:
        enabled: false
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for pack id used as risk class")
	}
	if !strings.Contains(err.Error(), "concurrency.go") {
		t.Errorf("error %q does not name concurrency.go", err)
	}
}

func TestKnownRiskClassesMatchDefaultPasses(t *testing.T) {
	got := KnownRiskClasses()
	if len(got) != len(defaultPasses) {
		t.Fatalf("KnownRiskClasses len = %d, want %d", len(got), len(defaultPasses))
	}
	for i, c := range defaultPasses {
		if got[i] != c {
			t.Errorf("KnownRiskClasses[%d] = %q, want %q", i, got[i], c)
		}
	}
}
