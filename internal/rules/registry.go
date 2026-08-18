package rules

import (
	"encoding/json"
	"fmt"
	"sort"
	"text/template"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

// Registry is the set of embedded packs plus shared triage templates.
type Registry struct {
	packs         map[string]*Pack
	order         []string
	triageSys     *template.Template
	triageUser    *template.Template
	triageSchema  json.RawMessage
	criticSys     *template.Template
	criticUser    *template.Template
	criticSchema  json.RawMessage
	summarySys    *template.Template
	summaryUser   *template.Template
	summarySchema json.RawMessage
}

func newRegistry() *Registry {
	return &Registry{packs: make(map[string]*Pack)}
}

func (r *Registry) add(p *Pack) error {
	if p == nil || p.ID == "" {
		return fmt.Errorf("pack: empty id")
	}
	if _, dup := r.packs[p.ID]; dup {
		return fmt.Errorf("pack %q: duplicate id", p.ID)
	}
	r.packs[p.ID] = p
	r.order = append(r.order, p.ID)
	sort.Strings(r.order)
	return nil
}

// IDs returns every pack identifier in sorted order, including disabled packs.
func (r *Registry) IDs() []string {
	if r == nil {
		return nil
	}
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// Pack returns a pack by identifier, including disabled packs.
func (r *Registry) Pack(id string) (*Pack, bool) {
	if r == nil {
		return nil, false
	}
	p, ok := r.packs[id]
	return p, ok
}

// PackEnabled reports whether id is present and not disabled by config.
func (r *Registry) PackEnabled(id string) bool {
	p, ok := r.Pack(id)
	return ok && p.enabled
}

// Lookup prefers a language-specific pack `{class}.{lang}` when it exists and
// is enabled, then the language-agnostic `{class}` pack. Unknown class yields
// ok=false. LangOther uses the agnostic pack only.
func (r *Registry) Lookup(class RiskClass, lang model.Language) (*Pack, bool) {
	if r == nil {
		return nil, false
	}
	if !knownRiskClass(class) {
		return nil, false
	}
	if lang != "" && lang != model.LangOther {
		specific := string(class) + "." + string(lang)
		if p, ok := r.packs[specific]; ok && p.enabled && p.AppliesTo(lang) {
			return p, true
		}
	}
	if p, ok := r.packs[string(class)]; ok && p.enabled && p.AppliesTo(lang) {
		return p, true
	}
	return nil, false
}

// Apply overlays config.Review.Packs: enable/disable, severity cap, min
// confidence. Unknown identifiers are errors so a typo cannot be silent.
func (r *Registry) Apply(cfg config.Review) error {
	if r == nil {
		return fmt.Errorf("rules: nil registry")
	}
	ids := make([]string, 0, len(cfg.Packs))
	for id := range cfg.Packs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ov := cfg.Packs[id]
		p, ok := r.packs[id]
		if !ok {
			return fmt.Errorf("review.packs: unknown pack identifier %q", id)
		}
		if ov.Enabled != nil {
			p.enabled = *ov.Enabled
		}
		if ov.SeverityCap != nil {
			sev, err := model.ParseSeverity(*ov.SeverityCap)
			if err != nil {
				return fmt.Errorf("review.packs.%s.severity_cap: %w", id, err)
			}
			p.SeverityCap = sev
			clipped, err := clipSeverityEnum(p.schemaBase, sev)
			if err != nil {
				return fmt.Errorf("review.packs.%s.schema: %w", id, err)
			}
			p.Schema = clipped
		}
		if ov.MinConfidence != nil {
			p.Evidence.MinConfidence = *ov.MinConfidence
		}
	}
	return nil
}
