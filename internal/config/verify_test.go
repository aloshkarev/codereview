package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadOmitsVerifyUsesPointerDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	v := cfg.Review.Verify
	if v.MaxConcurrency != nil {
		t.Errorf("omitted max_concurrency = %v, want nil", *v.MaxConcurrency)
	}
	if v.CriticTimeout != nil {
		t.Errorf("omitted critic_timeout = %v, want nil", *v.CriticTimeout)
	}
	if v.DedupProximity != nil {
		t.Errorf("omitted dedup_proximity = %v, want nil", *v.DedupProximity)
	}
	if v.KeepOnUnusable != nil {
		t.Errorf("omitted keep_on_unusable = %v, want nil", *v.KeepOnUnusable)
	}
	if v.UnconstrainedFloor != nil {
		t.Errorf("omitted unconstrained_floor = %v, want nil", *v.UnconstrainedFloor)
	}
	if v.MinConfidence != nil {
		t.Errorf("omitted min_confidence = %v, want nil", *v.MinConfidence)
	}
	if v.Concurrency() != DefaultVerifyMaxConcurrency {
		t.Errorf("Concurrency() = %d, want %d", v.Concurrency(), DefaultVerifyMaxConcurrency)
	}
	if v.Timeout() != DefaultVerifyCriticTimeout {
		t.Errorf("Timeout() = %s, want %s", v.Timeout(), DefaultVerifyCriticTimeout)
	}
	if v.Proximity() != DefaultVerifyDedupProximity {
		t.Errorf("Proximity() = %d, want %d", v.Proximity(), DefaultVerifyDedupProximity)
	}
	if !v.KeepFindingOnUnusable() {
		t.Error("KeepFindingOnUnusable() = false, want true")
	}
	if v.UnconstrainedMin() != DefaultVerifyUnconstrainedFloor {
		t.Errorf("UnconstrainedMin() = %v, want %v", v.UnconstrainedMin(), DefaultVerifyUnconstrainedFloor)
	}
	if v.ConfidenceFloor(0.6) != 0.6 {
		t.Errorf("ConfidenceFloor(0.6) = %v, want 0.6", v.ConfidenceFloor(0.6))
	}
}

func TestLoadVerifyExplicitZeroProximityAndFloor(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  verify:
    dedup_proximity: 0
    unconstrained_floor: 0
    min_confidence: 0
    keep_on_unusable: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	v := cfg.Review.Verify
	if v.DedupProximity == nil || *v.DedupProximity != 0 {
		t.Errorf("dedup_proximity = %v, want explicit 0", v.DedupProximity)
	}
	if v.Proximity() != 0 {
		t.Errorf("Proximity() = %d, want 0", v.Proximity())
	}
	if v.UnconstrainedFloor == nil || *v.UnconstrainedFloor != 0 {
		t.Errorf("unconstrained_floor = %v, want explicit 0", v.UnconstrainedFloor)
	}
	if v.UnconstrainedMin() != 0 {
		t.Errorf("UnconstrainedMin() = %v, want 0", v.UnconstrainedMin())
	}
	if v.MinConfidence == nil || *v.MinConfidence != 0 {
		t.Errorf("min_confidence = %v, want explicit 0", v.MinConfidence)
	}
	if v.ConfidenceFloor(0.6) != 0 {
		t.Errorf("ConfidenceFloor override = %v, want 0", v.ConfidenceFloor(0.6))
	}
	if v.KeepOnUnusable == nil || *v.KeepOnUnusable {
		t.Errorf("keep_on_unusable = %v, want explicit false", v.KeepOnUnusable)
	}
	if v.KeepFindingOnUnusable() {
		t.Error("KeepFindingOnUnusable() = true, want false")
	}
}

func TestLoadVerifyExplicitZeroConcurrencyRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  verify:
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

func TestLoadVerifyExplicitZeroTimeoutRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  verify:
    critic_timeout: 0s
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for critic_timeout: 0s")
	}
	if !strings.Contains(err.Error(), "critic_timeout") {
		t.Errorf("error %q does not name critic_timeout", err)
	}
}

func TestLoadVerifyPointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  verify:
    max_concurrency: 3
    critic_timeout: 45s
    dedup_proximity: 1
    unconstrained_floor: 0.75
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	v := cfg.Review.Verify
	if v.MaxConcurrency == nil || *v.MaxConcurrency != 3 {
		t.Errorf("max_concurrency = %v, want 3", v.MaxConcurrency)
	}
	if v.CriticTimeout == nil || time.Duration(*v.CriticTimeout) != 45*time.Second {
		t.Errorf("critic_timeout = %v, want 45s", v.CriticTimeout)
	}
	if v.Concurrency() != 3 {
		t.Errorf("Concurrency() = %d, want 3", v.Concurrency())
	}
	if v.Timeout() != 45*time.Second {
		t.Errorf("Timeout() = %s, want 45s", v.Timeout())
	}
	if v.Proximity() != 1 {
		t.Errorf("Proximity() = %d, want 1", v.Proximity())
	}
	if v.UnconstrainedMin() != 0.75 {
		t.Errorf("UnconstrainedMin() = %v, want 0.75", v.UnconstrainedMin())
	}
}

func TestLoadVerifyRejectsOutOfRangeFloors(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  verify:
    unconstrained_floor: 1.5
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for unconstrained_floor 1.5")
	}
	if !strings.Contains(err.Error(), "unconstrained_floor") {
		t.Errorf("error %q does not name unconstrained_floor", err)
	}
}
