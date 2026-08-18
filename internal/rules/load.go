package rules

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"text/template"

	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
)

//go:embed packs schema templates
var embedded embed.FS

type packFile struct {
	ID               string      `json:"id"`
	Version          string      `json:"version"`
	RiskClass        string      `json:"risk_class"`
	Title            string      `json:"title"`
	Languages        []string    `json:"languages"`
	LanguageAgnostic bool        `json:"language_agnostic"`
	Role             string      `json:"role"`
	SeverityCap      string      `json:"severity_cap"`
	Evidence         EvidenceReq `json:"evidence"`
}

// Load reads the embedded pack registry and validates every pack.
func Load() (*Registry, error) {
	return LoadFrom(embedded)
}

// LoadFrom reads packs from fsys. Layout: packs/<id>/pack.json, packs/<id>/system.tmpl,
// schema/{findings,triage,critic,summary}.json, templates/{review_user,triage_*,critic_*,summary_*}.tmpl.
func LoadFrom(fsys fs.FS) (*Registry, error) {
	if fsys == nil {
		return nil, fmt.Errorf("rules: nil fs")
	}
	schemaRaw, err := fs.ReadFile(fsys, "schema/findings.json")
	if err != nil {
		return nil, fmt.Errorf("read findings schema: %w", err)
	}
	if err := schemaKeywordError(schemaRaw); err != nil {
		return nil, fmt.Errorf("findings schema: %w", err)
	}
	if !json.Valid(schemaRaw) {
		return nil, fmt.Errorf("findings schema: invalid JSON")
	}
	userSrc, err := fs.ReadFile(fsys, "templates/review_user.tmpl")
	if err != nil {
		return nil, fmt.Errorf("read review user template: %w", err)
	}
	sharedUser, err := parseTemplate("review_user", string(userSrc))
	if err != nil {
		return nil, fmt.Errorf("parse review user template: %w", err)
	}

	reg := newRegistry()
	triageSysSrc, err := fs.ReadFile(fsys, "templates/triage_system.tmpl")
	if err != nil {
		return nil, fmt.Errorf("read triage system template: %w", err)
	}
	triageUserSrc, err := fs.ReadFile(fsys, "templates/triage_user.tmpl")
	if err != nil {
		return nil, fmt.Errorf("read triage user template: %w", err)
	}
	reg.triageSys, err = parseTemplate("triage_system", string(triageSysSrc))
	if err != nil {
		return nil, fmt.Errorf("parse triage system template: %w", err)
	}
	reg.triageUser, err = parseTemplate("triage_user", string(triageUserSrc))
	if err != nil {
		return nil, fmt.Errorf("parse triage user template: %w", err)
	}
	triageSchema, err := fs.ReadFile(fsys, "schema/triage.json")
	if err != nil {
		return nil, fmt.Errorf("read triage schema: %w", err)
	}
	if err := schemaKeywordError(triageSchema); err != nil {
		return nil, fmt.Errorf("triage schema: %w", err)
	}
	reg.triageSchema = json.RawMessage(triageSchema)

	if err := loadSharedPrompt(fsys, reg, "critic"); err != nil {
		return nil, err
	}
	if err := loadSharedPrompt(fsys, reg, "summary"); err != nil {
		return nil, err
	}

	err = fs.WalkDir(fsys, "packs", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "pack.json" {
			return nil
		}
		pack, err := loadPack(fsys, path.Dir(p), schemaRaw, sharedUser)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if err := reg.add(pack); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load packs: %w", err)
	}
	if len(reg.packs) == 0 {
		return nil, fmt.Errorf("load packs: none found")
	}
	for _, id := range reg.order {
		if err := ValidatePack(reg.packs[id]); err != nil {
			return nil, fmt.Errorf("validate pack %q: %w", id, err)
		}
	}
	return reg, nil
}

func loadPack(fsys fs.FS, dir string, schema json.RawMessage, sharedUser *template.Template) (*Pack, error) {
	raw, err := fs.ReadFile(fsys, path.Join(dir, "pack.json"))
	if err != nil {
		return nil, fmt.Errorf("read pack.json: %w", err)
	}
	var spec packFile
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("parse pack.json: %w", err)
	}
	if spec.ID == "" {
		return nil, fmt.Errorf("empty id")
	}
	if spec.Version == "" {
		return nil, fmt.Errorf("empty version")
	}
	if spec.Title == "" {
		return nil, fmt.Errorf("empty title")
	}
	class := RiskClass(spec.RiskClass)
	if !knownRiskClass(class) {
		return nil, fmt.Errorf("unknown risk class %q", spec.RiskClass)
	}
	if spec.Role == "" {
		return nil, fmt.Errorf("empty role")
	}
	cap, err := model.ParseSeverity(spec.SeverityCap)
	if err != nil {
		return nil, fmt.Errorf("severity_cap: %w", err)
	}
	var langs []model.Language
	for _, s := range spec.Languages {
		lang, ok := parseLanguage(s)
		if !ok {
			return nil, fmt.Errorf("unknown language %q", s)
		}
		langs = append(langs, lang)
	}
	if !spec.LanguageAgnostic && len(langs) == 0 {
		return nil, fmt.Errorf("declare at least one language or set language_agnostic")
	}
	if spec.LanguageAgnostic && len(langs) > 0 {
		return nil, fmt.Errorf("language_agnostic pack must not list languages")
	}

	sysSrc, err := fs.ReadFile(fsys, path.Join(dir, "system.tmpl"))
	if err != nil {
		return nil, fmt.Errorf("read system.tmpl: %w", err)
	}
	sysTmpl, err := parseTemplate(spec.ID+".system", string(sysSrc))
	if err != nil {
		return nil, fmt.Errorf("parse system.tmpl: %w", err)
	}
	userTmpl := sharedUser
	if userSrc, err := fs.ReadFile(fsys, path.Join(dir, "user.tmpl")); err == nil {
		userTmpl, err = parseTemplate(spec.ID+".user", string(userSrc))
		if err != nil {
			return nil, fmt.Errorf("parse user.tmpl: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read user.tmpl: %w", err)
	}

	prepared, err := llm.PrepareSchema(schema)
	if err != nil {
		return nil, fmt.Errorf("prepare schema: %w", err)
	}
	clipped, err := clipSeverityEnum(prepared, cap)
	if err != nil {
		return nil, fmt.Errorf("clip severity enum: %w", err)
	}

	p := &Pack{
		ID:          spec.ID,
		Version:     spec.Version,
		RiskClass:   class,
		Title:       spec.Title,
		Languages:   langs,
		Agnostic:    spec.LanguageAgnostic,
		Role:        spec.Role,
		SeverityCap: cap,
		Evidence:    spec.Evidence,
		Schema:      clipped,
		enabled:     true,
		schemaBase:  prepared,
		sysTmpl:     sysTmpl,
		userTmpl:    userTmpl,
	}
	return p, nil
}

func parseTemplate(name, src string) (*template.Template, error) {
	return template.New(name).Option("missingkey=error").Parse(src)
}

func loadSharedPrompt(fsys fs.FS, reg *Registry, kind string) error {
	sysSrc, err := fs.ReadFile(fsys, path.Join("templates", kind+"_system.tmpl"))
	if err != nil {
		return fmt.Errorf("read %s system template: %w", kind, err)
	}
	userSrc, err := fs.ReadFile(fsys, path.Join("templates", kind+"_user.tmpl"))
	if err != nil {
		return fmt.Errorf("read %s user template: %w", kind, err)
	}
	schemaRaw, err := fs.ReadFile(fsys, path.Join("schema", kind+".json"))
	if err != nil {
		return fmt.Errorf("read %s schema: %w", kind, err)
	}
	if err := schemaKeywordError(schemaRaw); err != nil {
		return fmt.Errorf("%s schema: %w", kind, err)
	}
	sysTmpl, err := parseTemplate(kind+"_system", string(sysSrc))
	if err != nil {
		return fmt.Errorf("parse %s system template: %w", kind, err)
	}
	userTmpl, err := parseTemplate(kind+"_user", string(userSrc))
	if err != nil {
		return fmt.Errorf("parse %s user template: %w", kind, err)
	}
	switch kind {
	case "critic":
		reg.criticSys = sysTmpl
		reg.criticUser = userTmpl
		reg.criticSchema = json.RawMessage(schemaRaw)
	case "summary":
		reg.summarySys = sysTmpl
		reg.summaryUser = userTmpl
		reg.summarySchema = json.RawMessage(schemaRaw)
	default:
		return fmt.Errorf("unknown shared prompt %q", kind)
	}
	return nil
}

// ValidatePack checks identity, taxonomy, languages, schema subset, evidence,
// and that templates render with a representative input.
func ValidatePack(p *Pack) error {
	if p == nil {
		return fmt.Errorf("nil pack")
	}
	if p.ID == "" {
		return fmt.Errorf("empty id")
	}
	if p.Version == "" {
		return fmt.Errorf("empty version")
	}
	if !knownRiskClass(p.RiskClass) {
		return fmt.Errorf("unknown risk class %q", p.RiskClass)
	}
	if !p.Agnostic && len(p.Languages) == 0 {
		return fmt.Errorf("declare at least one language or set language_agnostic")
	}
	if p.Role == "" {
		return fmt.Errorf("empty role")
	}
	if !p.SeverityCap.Valid() {
		return fmt.Errorf("invalid severity_cap %q", p.SeverityCap)
	}
	if err := schemaKeywordError(p.Schema); err != nil {
		return err
	}
	if !p.Evidence.RequireSpan || !p.Evidence.SpanMustMatchFile {
		return fmt.Errorf("evidence must require a matching span")
	}
	if p.Evidence.MinSpans < 1 {
		return fmt.Errorf("evidence min_spans must be >= 1")
	}
	if p.Evidence.MinConfidence < 0 || p.Evidence.MinConfidence > 1 {
		return fmt.Errorf("evidence min_confidence must be in [0,1]")
	}
	if p.sysTmpl == nil || p.userTmpl == nil {
		return fmt.Errorf("missing templates")
	}
	if _, err := p.Render(representativeInput(p)); err != nil {
		return fmt.Errorf("render: %w", err)
	}
	return nil
}

func representativeInput(p *Pack) Input {
	lang := model.LangGo
	if len(p.Languages) > 0 {
		lang = p.Languages[0]
	}
	return Input{
		Language:     lang,
		Path:         "pkg/f.go",
		Hunk:         "0012| x := 1\n",
		Enclosing:    "func F() {\n\tx := 1\n}\n",
		BudgetTokens: 2000,
		MRTitle:      "example",
	}
}

func execTemplate(tmpl *template.Template, data any) (string, error) {
	if tmpl == nil {
		return "", fmt.Errorf("nil template")
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}
