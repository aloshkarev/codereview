package config

import "testing"

func TestLoadOmitsPublishPointersDefaultsOn(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Publish.Inline != nil {
		t.Errorf("omitted inline = %v, want nil", *cfg.Publish.Inline)
	}
	if cfg.Publish.Summary != nil {
		t.Errorf("omitted summary = %v, want nil", *cfg.Publish.Summary)
	}
	if cfg.Publish.CommitStatus != nil {
		t.Errorf("omitted commit_status = %v, want nil", *cfg.Publish.CommitStatus)
	}
	if !cfg.Publish.InlineEnabled() || !cfg.Publish.SummaryEnabled() || !cfg.Publish.CommitStatusEnabled() {
		t.Errorf("omitted publish flags: inline=%v summary=%v status=%v, want all on",
			cfg.Publish.InlineEnabled(), cfg.Publish.SummaryEnabled(), cfg.Publish.CommitStatusEnabled())
	}
	if cfg.Publish.DryRun {
		t.Error("omitted dry_run = true, want false")
	}
}

func TestLoadPublishExplicitFalseHonoured(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
publish:
  inline: false
  summary: false
  commit_status: false
  dry_run: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Publish.Inline == nil || *cfg.Publish.Inline {
		t.Errorf("inline = %v, want explicit false", cfg.Publish.Inline)
	}
	if cfg.Publish.Summary == nil || *cfg.Publish.Summary {
		t.Errorf("summary = %v, want explicit false", cfg.Publish.Summary)
	}
	if cfg.Publish.CommitStatus == nil || *cfg.Publish.CommitStatus {
		t.Errorf("commit_status = %v, want explicit false", cfg.Publish.CommitStatus)
	}
	if cfg.Publish.InlineEnabled() || cfg.Publish.SummaryEnabled() || cfg.Publish.CommitStatusEnabled() {
		t.Error("explicit false must disable inline, summary and commit status")
	}
}

func TestLoadPublishExplicitTruePreserved(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
publish:
  inline: true
  summary: true
  commit_status: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Publish.Inline == nil || !*cfg.Publish.Inline {
		t.Errorf("inline = %v, want explicit true", cfg.Publish.Inline)
	}
	if !cfg.Publish.InlineEnabled() || !cfg.Publish.SummaryEnabled() || !cfg.Publish.CommitStatusEnabled() {
		t.Error("explicit true must enable inline, summary and commit status")
	}
}
