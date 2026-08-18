package config

import (
	"strings"
	"testing"
)

func TestLoadOmitsAggregateUsesPointerDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	a := cfg.Review.Aggregate
	if a.SummaryLLM != nil {
		t.Errorf("omitted summary_llm = %v, want nil", *a.SummaryLLM)
	}
	if a.FailOnDegraded != nil {
		t.Errorf("omitted fail_on_degraded = %v, want nil", *a.FailOnDegraded)
	}
	if !a.SummaryEnabled() {
		t.Error("SummaryEnabled() = false, want true")
	}
	if !a.FailWhenDegraded() {
		t.Error("FailWhenDegraded() = false, want true")
	}
}

func TestLoadAggregateExplicitFalseHonoured(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  aggregate:
    summary_llm: false
    fail_on_degraded: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	a := cfg.Review.Aggregate
	if a.SummaryLLM == nil || *a.SummaryLLM {
		t.Errorf("summary_llm = %v, want explicit false", a.SummaryLLM)
	}
	if a.SummaryEnabled() {
		t.Error("SummaryEnabled() = true, want false")
	}
	if a.FailOnDegraded == nil || *a.FailOnDegraded {
		t.Errorf("fail_on_degraded = %v, want explicit false", a.FailOnDegraded)
	}
	if a.FailWhenDegraded() {
		t.Error("FailWhenDegraded() = true, want false")
	}
}

func TestLoadHonoursExplicitMaxFindingsZero(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  max_findings_per_file: 0
  max_findings_total: 0
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.MaxFindingsPerFile != 0 {
		t.Errorf("max_findings_per_file = %d, want explicit 0", cfg.Review.MaxFindingsPerFile)
	}
	if cfg.Review.MaxFindingsTotal != 0 {
		t.Errorf("max_findings_total = %d, want explicit 0", cfg.Review.MaxFindingsTotal)
	}
}

func TestLoadRejectsNegativeMaxFindings(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  max_findings_per_file: -1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for max_findings_per_file: -1")
	}
	if !strings.Contains(err.Error(), "max_findings_per_file") {
		t.Errorf("error %q does not name max_findings_per_file", err)
	}
}
