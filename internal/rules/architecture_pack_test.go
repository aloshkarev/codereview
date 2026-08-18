package rules

import (
	"strings"
	"testing"
)

func TestArchitecturePackIsNotHunkLocal(t *testing.T) {
	reg := mustLoad(t)
	p, ok := reg.Pack("architecture")
	if !ok {
		t.Fatal("architecture pack missing")
	}
	if p.RiskClass != ClassArchitecture {
		t.Errorf("risk class = %s, want architecture", p.RiskClass)
	}
	if p.Role != "architecture" {
		t.Errorf("role = %q, want architecture", p.Role)
	}
	if p.Evidence.PrimaryOnChangedLine {
		t.Error("primary_on_changed_line must be false: caller sites live outside the diff")
	}
	if !p.Evidence.RequireCallerSite {
		t.Error("require_caller_site must be true")
	}
	if p.Evidence.MinSpans < 2 {
		t.Errorf("min_spans = %d, want >= 2", p.Evidence.MinSpans)
	}
	if !p.Agnostic {
		t.Error("architecture pack must be language-agnostic")
	}
	prompt, err := p.Render(representativeInput(p))
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, banned := range []string{"separation of concerns", "tight coupling", "increases coupling"} {
		if !strings.Contains(strings.ToLower(prompt.System), banned) {
			t.Errorf("system prompt must explicitly exclude %q", banned)
		}
	}
	if !strings.Contains(prompt.System, "distinctive fragment") {
		t.Error("system prompt must require quoting both evidence spans")
	}
	if !strings.Contains(prompt.System, "crev.architecture.api-break") {
		t.Error("system prompt must allowlist crev.architecture.api-break")
	}
	if strings.Contains(prompt.System, "propose a patch") && strings.Contains(prompt.System, "You may propose a patch") {
		t.Error("architecture prompt must not invite patches")
	}
}
