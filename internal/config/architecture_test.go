package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadOmitsArchitectureUsesPointerDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	a := cfg.Review.Architecture
	if a.Enabled != nil {
		t.Errorf("omitted enabled = %v, want nil", *a.Enabled)
	}
	if a.MaxDepth != nil {
		t.Errorf("omitted max_depth = %v, want nil", *a.MaxDepth)
	}
	if a.MaxCallers != nil {
		t.Errorf("omitted max_callers = %v, want nil", *a.MaxCallers)
	}
	if a.PassTimeout != nil {
		t.Errorf("omitted pass_timeout = %v, want nil", *a.PassTimeout)
	}
	if !a.EnabledPass() {
		t.Error("EnabledPass() = false, want true when omitted")
	}
	if a.Depth() != DefaultArchitectureMaxDepth {
		t.Errorf("Depth() = %d, want %d", a.Depth(), DefaultArchitectureMaxDepth)
	}
	if a.CallerCap() != DefaultArchitectureMaxCallers {
		t.Errorf("CallerCap() = %d, want %d", a.CallerCap(), DefaultArchitectureMaxCallers)
	}
	if a.Timeout() != DefaultArchitecturePassTimeout {
		t.Errorf("Timeout() = %s, want %s", a.Timeout(), DefaultArchitecturePassTimeout)
	}
	if len(a.Layers) != 0 {
		t.Errorf("omitted layers = %#v, want empty (layering disabled)", a.Layers)
	}
}

func TestLoadArchitecturePointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    enabled: true
    max_depth: 3
    max_callers: 8
    pass_timeout: 45s
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	a := cfg.Review.Architecture
	if a.Enabled == nil || !*a.Enabled {
		t.Errorf("enabled = %v, want explicit true", a.Enabled)
	}
	if a.MaxDepth == nil || *a.MaxDepth != 3 {
		t.Errorf("max_depth = %v, want 3", a.MaxDepth)
	}
	if a.MaxCallers == nil || *a.MaxCallers != 8 {
		t.Errorf("max_callers = %v, want 8", a.MaxCallers)
	}
	if a.PassTimeout == nil || time.Duration(*a.PassTimeout) != 45*time.Second {
		t.Errorf("pass_timeout = %v, want 45s", a.PassTimeout)
	}
	if a.Depth() != 3 || a.CallerCap() != 8 || a.Timeout() != 45*time.Second {
		t.Errorf("accessors depth=%d callers=%d timeout=%s", a.Depth(), a.CallerCap(), a.Timeout())
	}
}

func TestLoadArchitectureExplicitFalseDisables(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Architecture.Enabled == nil || *cfg.Review.Architecture.Enabled {
		t.Errorf("enabled = %v, want explicit false", cfg.Review.Architecture.Enabled)
	}
	if cfg.Review.Architecture.EnabledPass() {
		t.Error("EnabledPass() = true, want false")
	}
}

func TestLoadArchitectureExplicitZeroRejected(t *testing.T) {
	tests := []struct {
		name    string
		snippet string
		want    string
	}{
		{
			name: "max_depth 0",
			snippet: `
review:
  architecture:
    max_depth: 0
`,
			want: "max_depth",
		},
		{
			name: "max_callers 0",
			snippet: `
review:
  architecture:
    max_callers: 0
`,
			want: "max_callers",
		},
		{
			name: "pass_timeout 0s",
			snippet: `
review:
  architecture:
    pass_timeout: 0s
`,
			want: "pass_timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, minimalYAML+tt.snippet)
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

func TestLoadArchitectureLayers(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    layers:
      - name: api
        paths: ["internal/api"]
        may_depend_on: ["api", "service"]
      - name: service
        paths: ["internal/service"]
        may_depend_on: ["service"]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	layers := cfg.Review.Architecture.Layers
	if len(layers) != 2 {
		t.Fatalf("layers = %d, want 2", len(layers))
	}
	if layers[0].Name != "api" || len(layers[0].Paths) != 1 || layers[0].Paths[0] != "internal/api" {
		t.Errorf("layers[0] = %+v", layers[0])
	}
	if got := layers[0].MayDependOn; len(got) != 2 || got[0] != "api" || got[1] != "service" {
		t.Errorf("api.may_depend_on = %v", got)
	}
}

func TestValidateRejectsUnknownLayerInMayDependOn(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    layers:
      - name: api
        paths: ["internal/api"]
        may_depend_on: ["db"]
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for unknown layer db")
	}
	if !strings.Contains(err.Error(), "db") {
		t.Errorf("error %q does not name unknown layer db", err)
	}
}

func TestValidateRejectsDuplicateLayerName(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    layers:
      - name: api
        paths: ["internal/api"]
        may_depend_on: ["api"]
      - name: api
        paths: ["pkg/api"]
        may_depend_on: ["api"]
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for duplicate layer name")
	}
	if !strings.Contains(err.Error(), "api") {
		t.Errorf("error %q does not name duplicate layer api", err)
	}
}

func TestValidateRejectsLayerEmptyNameOrPaths(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  architecture:
    layers:
      - name: ""
        paths: ["internal/api"]
        may_depend_on: []
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for empty layer name")
	}
	if !strings.Contains(err.Error(), "name") {
		t.Errorf("error %q does not name the empty name", err)
	}
}

func TestKnownPackIdentifiersIncludesArchitecture(t *testing.T) {
	found := false
	for _, id := range KnownPackIdentifiers() {
		if id == "architecture" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("KnownPackIdentifiers missing architecture")
	}
	for _, class := range defaultPasses {
		if class == "architecture" {
			t.Fatal("architecture must not be a hunk triage pass in defaultPasses")
		}
	}
}
