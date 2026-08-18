package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadOmitsPacksKeepsAllEnabled(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.Packs != nil && len(cfg.Review.Packs) != 0 {
		t.Errorf("omitted review.packs = %#v, want empty (all embedded packs enabled)", cfg.Review.Packs)
	}
}

func TestLoadPackOverridePointers(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  packs:
    performance:
      enabled: false
    security:
      severity_cap: critical
      min_confidence: 0.75
    correctness:
      min_confidence: 0
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	perf, ok := cfg.Review.Packs["performance"]
	if !ok {
		t.Fatal("missing performance override")
	}
	if perf.Enabled == nil || *perf.Enabled {
		t.Errorf("performance.enabled = %v, want explicit false", perf.Enabled)
	}
	if perf.SeverityCap != nil {
		t.Errorf("omitted performance.severity_cap = %v, want nil", *perf.SeverityCap)
	}
	if perf.MinConfidence != nil {
		t.Errorf("omitted performance.min_confidence = %v, want nil", *perf.MinConfidence)
	}

	sec, ok := cfg.Review.Packs["security"]
	if !ok {
		t.Fatal("missing security override")
	}
	if sec.Enabled != nil {
		t.Errorf("omitted security.enabled = %v, want nil", *sec.Enabled)
	}
	if sec.SeverityCap == nil || *sec.SeverityCap != "critical" {
		t.Errorf("security.severity_cap = %v, want critical", sec.SeverityCap)
	}
	if sec.MinConfidence == nil || *sec.MinConfidence != 0.75 {
		t.Errorf("security.min_confidence = %v, want 0.75", sec.MinConfidence)
	}

	cor, ok := cfg.Review.Packs["correctness"]
	if !ok {
		t.Fatal("missing correctness override")
	}
	if cor.MinConfidence == nil || *cor.MinConfidence != 0 {
		t.Errorf("correctness.min_confidence = %v, want explicit 0", cor.MinConfidence)
	}
}

func TestValidateRejectsUnknownPackIdentifier(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
review:
  packs:
    not_a_real_pack:
      enabled: false
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error for unknown pack identifier")
	}
	if !strings.Contains(err.Error(), "not_a_real_pack") {
		t.Errorf("error %q does not name the unknown identifier", err)
	}
}

func TestValidateRejectsPackOverrideShape(t *testing.T) {
	tests := []struct {
		name    string
		snippet string
		want    string
	}{
		{
			name: "invalid severity_cap",
			snippet: `
review:
  packs:
    security:
      severity_cap: banana
`,
			want: "severity_cap",
		},
		{
			name: "min_confidence below range",
			snippet: `
review:
  packs:
    security:
      min_confidence: -0.1
`,
			want: "min_confidence",
		},
		{
			name: "min_confidence above range",
			snippet: `
review:
  packs:
    security:
      min_confidence: 1.1
`,
			want: "min_confidence",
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

func TestKnownPackIdentifiersMatchDefaultPassesAndLanguagePacks(t *testing.T) {
	ids := KnownPackIdentifiers()
	if len(ids) == 0 {
		t.Fatal("KnownPackIdentifiers is empty")
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			t.Fatal("empty pack identifier")
		}
		if _, dup := seen[id]; dup {
			t.Errorf("duplicate pack identifier %q", id)
		}
		seen[id] = struct{}{}
	}
	for _, class := range defaultPasses {
		if _, ok := seen[class]; !ok {
			t.Errorf("risk class %q has no language-agnostic pack identifier", class)
		}
	}
	if !reflect.DeepEqual(defaultPasses, []string{
		"correctness", "concurrency", "memory", "error_handling",
		"security", "api_contract", "resource", "performance",
	}) {
		t.Errorf("defaultPasses drifted: %#v", defaultPasses)
	}
}
