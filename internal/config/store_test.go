package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadOmitsStorePointersUsesDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Store.Enabled != nil {
		t.Errorf("omitted enabled = %v, want nil", *cfg.Store.Enabled)
	}
	if cfg.Store.BusyTimeout != nil {
		t.Errorf("omitted busy_timeout = %v, want nil", *cfg.Store.BusyTimeout)
	}
	if cfg.Store.Prune.MaxAge != nil {
		t.Errorf("omitted prune.max_age = %v, want nil", *cfg.Store.Prune.MaxAge)
	}
	if !cfg.Store.EnabledStore() {
		t.Error("EnabledStore() = false, want true when omitted")
	}
	if cfg.Store.BusyWait() != DefaultStoreBusyTimeout {
		t.Errorf("BusyWait() = %s, want %s", cfg.Store.BusyWait(), DefaultStoreBusyTimeout)
	}
	if cfg.Store.PruneAge() != DefaultStorePruneMaxAge {
		t.Errorf("PruneAge() = %s, want %s", cfg.Store.PruneAge(), DefaultStorePruneMaxAge)
	}
	if cfg.Store.Prune.MaxOpenAge != nil {
		t.Errorf("omitted prune.max_open_age = %v, want nil", *cfg.Store.Prune.MaxOpenAge)
	}
	if cfg.Store.PruneOpenAge() != DefaultStorePruneMaxOpenAge {
		t.Errorf("PruneOpenAge() = %s, want %s", cfg.Store.PruneOpenAge(), DefaultStorePruneMaxOpenAge)
	}
	if cfg.Store.Path != ".crev/state.db" {
		t.Errorf("path default = %q", cfg.Store.Path)
	}
}

func TestLoadStorePointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  enabled: true
  path: /var/lib/crev/state.db
  busy_timeout: 8s
  prune:
    max_age: 48h
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Store.Enabled == nil || !*cfg.Store.Enabled {
		t.Errorf("enabled = %v, want explicit true", cfg.Store.Enabled)
	}
	if cfg.Store.Path != "/var/lib/crev/state.db" {
		t.Errorf("path = %q", cfg.Store.Path)
	}
	if cfg.Store.BusyTimeout == nil || time.Duration(*cfg.Store.BusyTimeout) != 8*time.Second {
		t.Errorf("busy_timeout = %v, want 8s", cfg.Store.BusyTimeout)
	}
	if cfg.Store.Prune.MaxAge == nil || time.Duration(*cfg.Store.Prune.MaxAge) != 48*time.Hour {
		t.Errorf("prune.max_age = %v, want 48h", cfg.Store.Prune.MaxAge)
	}
	if !cfg.Store.EnabledStore() || cfg.Store.BusyWait() != 8*time.Second || cfg.Store.PruneAge() != 48*time.Hour {
		t.Errorf("accessors enabled=%v wait=%s age=%s", cfg.Store.EnabledStore(), cfg.Store.BusyWait(), cfg.Store.PruneAge())
	}
}

func TestLoadStoreMaxOpenAgePreservedAndZeroRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  prune:
    max_open_age: 24h
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Store.Prune.MaxOpenAge == nil || time.Duration(*cfg.Store.Prune.MaxOpenAge) != 24*time.Hour {
		t.Errorf("max_open_age = %v, want 24h", cfg.Store.Prune.MaxOpenAge)
	}
	if cfg.Store.PruneOpenAge() != 24*time.Hour {
		t.Errorf("PruneOpenAge() = %s", cfg.Store.PruneOpenAge())
	}
	path = writeConfig(t, minimalYAML+`
store:
  prune:
    max_open_age: 0s
`)
	_, err = Load(path)
	if err == nil {
		t.Fatal("expected validation error for prune.max_open_age: 0s")
	}
	if !strings.Contains(err.Error(), "max_open_age") {
		t.Errorf("error %q does not name max_open_age", err)
	}
}

func TestLoadStoreExplicitFalseDisables(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  enabled: false
  path: ""
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load disabled store: %v", err)
	}
	if cfg.Store.Enabled == nil || *cfg.Store.Enabled {
		t.Errorf("enabled = %v, want explicit false", cfg.Store.Enabled)
	}
	if cfg.Store.EnabledStore() {
		t.Error("EnabledStore() = true, want false")
	}
}

func TestLoadStoreEmptyPathWhenEnabledRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  enabled: true
  path: ""
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for empty path when enabled")
	}
	if !strings.Contains(err.Error(), "store.path") {
		t.Errorf("error %q does not name store.path", err)
	}
}

func TestLoadStoreOmittedEnabledEmptyPathRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  path: ""
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for empty path when store defaults to enabled")
	}
	if !strings.Contains(err.Error(), "store.path") {
		t.Errorf("error %q does not name store.path", err)
	}
}

func TestLoadStoreExplicitZeroBusyTimeoutRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  busy_timeout: 0s
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for busy_timeout: 0s")
	}
	if !strings.Contains(err.Error(), "busy_timeout") {
		t.Errorf("error %q does not name busy_timeout", err)
	}
}

func TestLoadStoreNegativeBusyTimeoutRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  busy_timeout: -1s
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for negative busy_timeout")
	}
	if !strings.Contains(err.Error(), "busy_timeout") {
		t.Errorf("error %q does not name busy_timeout", err)
	}
}

func TestLoadStoreExplicitZeroPruneMaxAgeRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
store:
  prune:
    max_age: 0s
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for prune.max_age: 0s")
	}
	if !strings.Contains(err.Error(), "max_age") {
		t.Errorf("error %q does not name max_age", err)
	}
}
