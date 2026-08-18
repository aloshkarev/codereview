package rules

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/llm"
	"gitlab.local/tools/codereview/internal/model"
)

func mustLoad(t *testing.T) *Registry {
	t.Helper()
	reg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return reg
}

func TestLookupEveryClassEveryLanguage(t *testing.T) {
	reg := mustLoad(t)
	langs := []model.Language{model.LangC, model.LangCPP, model.LangRust, model.LangGo, model.LangPython}
	for _, class := range AllRiskClasses() {
		for _, lang := range langs {
			p, ok := reg.Lookup(class, lang)
			if !ok {
				t.Errorf("Lookup(%s, %s) not found", class, lang)
				continue
			}
			if p.RiskClass != class {
				t.Errorf("Lookup(%s, %s).RiskClass = %s", class, lang, p.RiskClass)
			}
			if !p.AppliesTo(lang) {
				t.Errorf("Lookup(%s, %s) pack %q does not apply to %s", class, lang, p.ID, lang)
			}
		}
	}
}

func TestLookupPrefersLanguageSpecificPack(t *testing.T) {
	reg := mustLoad(t)
	cases := []struct {
		class RiskClass
		lang  model.Language
		want  string
	}{
		{ClassConcurrency, model.LangGo, "concurrency.go"},
		{ClassConcurrency, model.LangRust, "concurrency.rust"},
		{ClassConcurrency, model.LangPython, "concurrency"},
		{ClassMemory, model.LangC, "memory.c"},
		{ClassMemory, model.LangCPP, "memory.cpp"},
		{ClassMemory, model.LangRust, "memory.rust"},
		{ClassMemory, model.LangGo, "memory"},
		{ClassCorrectness, model.LangGo, "correctness"},
	}
	for _, tc := range cases {
		p, ok := reg.Lookup(tc.class, tc.lang)
		if !ok {
			t.Errorf("Lookup(%s, %s) not found", tc.class, tc.lang)
			continue
		}
		if p.ID != tc.want {
			t.Errorf("Lookup(%s, %s) = %q, want %q", tc.class, tc.lang, p.ID, tc.want)
		}
	}
}

func TestLookupUnknownClass(t *testing.T) {
	reg := mustLoad(t)
	if _, ok := reg.Lookup(RiskClass("not_a_class"), model.LangGo); ok {
		t.Fatal("Lookup of unknown class must fail")
	}
}

func TestLoadValidatesEveryEmbeddedPack(t *testing.T) {
	reg := mustLoad(t)
	ids := reg.IDs()
	if len(ids) == 0 {
		t.Fatal("no packs loaded")
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			t.Errorf("duplicate pack id %q", id)
		}
		seen[id] = struct{}{}
		p, ok := reg.Pack(id)
		if !ok {
			t.Fatalf("IDs listed %q but Pack(%q) missed", id, id)
		}
		if err := ValidatePack(p); err != nil {
			t.Errorf("pack %q: %v", id, err)
		}
	}
	for _, want := range config.KnownPackIdentifiers() {
		if _, ok := seen[want]; !ok {
			t.Errorf("config known pack %q is not in the registry", want)
		}
	}
	for id := range seen {
		found := false
		for _, want := range config.KnownPackIdentifiers() {
			if want == id {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("registry pack %q is not in config.KnownPackIdentifiers", id)
		}
	}
}

func TestTriageSchemaEnumMatchesTaxonomy(t *testing.T) {
	reg := mustLoad(t)
	var sch struct {
		Properties struct {
			Classes struct {
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"classes"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(reg.triageSchema, &sch); err != nil {
		t.Fatalf("unmarshal triage schema: %v", err)
	}
	want := make([]string, 0, 8)
	for _, c := range AllRiskClasses() {
		want = append(want, string(c))
	}
	if !reflect.DeepEqual(sch.Properties.Classes.Items.Enum, want) {
		t.Errorf("triage schema enum = %#v, want taxonomy %#v", sch.Properties.Classes.Items.Enum, want)
	}
}

func TestLoadFromRejectsMalformedPack(t *testing.T) {
	fsys := overlayMapFS(fstest.MapFS{
		"packs/broken/pack.json": &fstest.MapFile{Data: []byte(`{"id":""}`)},
	})
	_, err := LoadFrom(fsys)
	if err == nil {
		t.Fatal("expected error for malformed pack")
	}
	if !strings.Contains(err.Error(), "empty id") {
		t.Errorf("error %q does not mention empty id", err)
	}
}

func TestLoadFromRejectsUnknownRiskClass(t *testing.T) {
	fsys := overlayMapFS(fstest.MapFS{
		"packs/x/pack.json": &fstest.MapFile{Data: []byte(`{
			"id":"x","version":"1","risk_class":"not_a_class",
			"title":"x","language_agnostic":true,"role":"review",
			"severity_cap":"major","evidence":{"require_span":true,"span_must_match_file":true,"primary_on_changed_line":true,"min_confidence":0.5,"min_spans":1}
		}`)},
		"packs/x/system.tmpl": &fstest.MapFile{Data: []byte("sys")},
	})
	_, err := LoadFrom(fsys)
	if err == nil {
		t.Fatal("expected unknown risk class error")
	}
	if !strings.Contains(err.Error(), "not_a_class") {
		t.Errorf("error %q does not name the class", err)
	}
}

func TestEveryPackSchemaIsSupportedAndAcceptsEmptyFindings(t *testing.T) {
	reg := mustLoad(t)
	empty := json.RawMessage(`{"findings":[]}`)
	sample := json.RawMessage(`{
		"findings":[{
			"rule_id":"crev.correctness.off-by-one",
			"title":"off-by-one in bound",
			"description":"loop uses <= len(xs) so the last iteration indexes past the slice",
			"severity":"major",
			"confidence":0.8,
			"path":"pkg/f.go",
			"start_line":12,
			"end_line":12,
			"evidence":[{"path":"pkg/f.go","start_line":12,"end_line":12,"snippet":"for i := 0; i <= len(xs); i++ {"}],
			"suggestion":"iterate with i < len(xs)",
			"cwe":"CWE-193"
		}]
	}`)
	for _, id := range reg.IDs() {
		p, _ := reg.Pack(id)
		if keywords := UnsupportedSchemaKeywords(p.Schema); len(keywords) > 0 {
			t.Errorf("pack %q schema uses unsupported keywords %v", id, keywords)
		}
		if err := llm.Validate(p.Schema, empty); err != nil {
			t.Errorf("pack %q empty findings: %v", id, err)
		}
		if err := llm.Validate(p.Schema, sample); err != nil {
			t.Errorf("pack %q sample findings: %v", id, err)
		}
	}
}

func TestEveryPackHasEvidenceRequirements(t *testing.T) {
	reg := mustLoad(t)
	twoSite := map[string]struct{}{
		"security": {}, "api_contract": {}, "architecture": {},
		"concurrency": {}, "concurrency.go": {}, "concurrency.rust": {},
	}
	for _, id := range reg.IDs() {
		p, _ := reg.Pack(id)
		ev := p.Evidence
		if !ev.RequireSpan || !ev.SpanMustMatchFile {
			t.Errorf("pack %q evidence: span presence/match must be required", id)
		}
		wantMin := 1
		if _, ok := twoSite[id]; ok {
			wantMin = 2
		}
		if ev.MinSpans < wantMin {
			t.Errorf("pack %q MinSpans = %d, want >= %d", id, ev.MinSpans, wantMin)
		}
		if ev.MinConfidence < 0 || ev.MinConfidence > 1 {
			t.Errorf("pack %q MinConfidence = %v", id, ev.MinConfidence)
		}
	}
	sec, ok := reg.Pack("security")
	if !ok || !sec.Evidence.RequireSourceAndSink {
		t.Error("security pack must require a named source and sink")
	}
	if !ok || !sec.Evidence.AllowRedactedSnippet {
		t.Error("security pack must allow redacted snippets for the secret/TLS shape")
	}
	if !ok || sec.Evidence.MinSpans != 2 {
		t.Error("security pack injection shape must require two spans")
	}
	api, ok := reg.Pack("api_contract")
	if !ok || !api.Evidence.RequireCallerSite {
		t.Error("api_contract pack must require a caller site")
	}
	arch, ok := reg.Pack("architecture")
	if !ok || !arch.Evidence.RequireCallerSite || arch.Evidence.MinSpans < 2 || arch.Evidence.PrimaryOnChangedLine {
		t.Error("architecture pack must require two spans including a caller, with primary not forced onto a changed line")
	}
	perf, ok := reg.Pack("performance")
	if !ok || !perf.Evidence.RequireHotPathReason {
		t.Error("performance pack must require a hot-path reason")
	}
}

func TestApplyConfigDisableAndOverrides(t *testing.T) {
	reg := mustLoad(t)
	disabled := false
	cap := "major"
	conf := 0.9
	err := reg.Apply(config.Review{
		Packs: map[string]config.PackConfig{
			"concurrency.go": {Enabled: &disabled},
			"security":       {SeverityCap: &cap, MinConfidence: &conf},
		},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	p, ok := reg.Lookup(ClassConcurrency, model.LangGo)
	if !ok {
		t.Fatal("disabling concurrency.go should fall back to agnostic concurrency")
	}
	if p.ID != "concurrency" {
		t.Errorf("fallback after disable = %q, want concurrency", p.ID)
	}
	if _, ok := reg.Pack("concurrency.go"); ok && reg.PackEnabled("concurrency.go") {
		t.Error("concurrency.go should be disabled")
	}
	sec, _ := reg.Pack("security")
	if sec.SeverityCap != model.SeverityMajor {
		t.Errorf("security cap = %s, want major", sec.SeverityCap)
	}
	if sec.Evidence.MinConfidence != 0.9 {
		t.Errorf("security min confidence = %v, want 0.9", sec.Evidence.MinConfidence)
	}
	over := findingPayload(t, "blocker", 0.8, 1)
	if err := llm.Validate(sec.Schema, over); err == nil {
		t.Fatal("security schema after cap overlay to major must reject blocker")
	}
}

func TestApplyConfigRejectsUnknownPack(t *testing.T) {
	reg := mustLoad(t)
	err := reg.Apply(config.Review{
		Packs: map[string]config.PackConfig{
			"nope": {},
		},
	})
	if err == nil {
		t.Fatal("expected unknown pack error")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Errorf("error %q does not name nope", err)
	}
}

func TestLoadFromUsesFS(t *testing.T) {
	fsys := overlayMapFS(fstest.MapFS{
		"templates/review_user.tmpl": &fstest.MapFile{Data: []byte("FILE {{.Path}}")},
		"packs/only/pack.json": &fstest.MapFile{Data: []byte(`{
			"id":"correctness","version":"1","risk_class":"correctness","title":"t",
			"language_agnostic":true,"role":"review","severity_cap":"major",
			"evidence":{"require_span":true,"span_must_match_file":true,"primary_on_changed_line":true,"min_confidence":0.6,"min_spans":1}
		}`)},
		"packs/only/system.tmpl": &fstest.MapFile{Data: []byte("SYS {{.Language}}")},
	})
	reg, err := LoadFrom(fsys)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if ids := reg.IDs(); !reflect.DeepEqual(ids, []string{"correctness"}) {
		t.Fatalf("IDs = %v, want exactly [correctness] from the map FS", ids)
	}
	p, ok := reg.Pack("correctness")
	if !ok {
		t.Fatal("expected correctness pack")
	}
	got, err := p.Render(representativeInput(p))
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if got.System != "SYS go" {
		t.Errorf("System = %q, want map-FS text SYS go", got.System)
	}
	if got.User != "FILE pkg/f.go" {
		t.Errorf("User = %q, want map-FS text FILE pkg/f.go", got.User)
	}
}

func findingPayload(t *testing.T, severity string, confidence float64, n int) json.RawMessage {
	t.Helper()
	type ev struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Snippet   string `json:"snippet"`
	}
	type finding struct {
		Title       string  `json:"title"`
		Description string  `json:"description"`
		Severity    string  `json:"severity"`
		Confidence  float64 `json:"confidence"`
		Path        string  `json:"path"`
		StartLine   int     `json:"start_line"`
		EndLine     int     `json:"end_line"`
		Evidence    []ev    `json:"evidence"`
	}
	items := make([]finding, n)
	for i := range items {
		items[i] = finding{
			Title:       "t",
			Description: "d",
			Severity:    severity,
			Confidence:  confidence,
			Path:        "pkg/f.go",
			StartLine:   12,
			EndLine:     12,
			Evidence:    []ev{{Path: "pkg/f.go", StartLine: 12, EndLine: 12, Snippet: "x"}},
		}
	}
	raw, err := json.Marshal(map[string]any{"findings": items})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return raw
}

func TestPackSchemaRejectsSeverityAboveCap(t *testing.T) {
	reg := mustLoad(t)
	order := []model.Severity{
		model.SeverityInfo, model.SeverityMinor, model.SeverityMajor,
		model.SeverityCritical, model.SeverityBlocker,
	}
	for _, id := range reg.IDs() {
		p, _ := reg.Pack(id)
		okPayload := findingPayload(t, string(p.SeverityCap), 0.8, 1)
		if err := llm.Validate(p.Schema, okPayload); err != nil {
			t.Errorf("pack %q must accept severity %s: %v", id, p.SeverityCap, err)
		}
		var above model.Severity
		found := false
		for i, s := range order {
			if s == p.SeverityCap && i+1 < len(order) {
				above = order[i+1]
				found = true
				break
			}
		}
		if !found {
			continue
		}
		bad := findingPayload(t, string(above), 0.8, 1)
		if err := llm.Validate(p.Schema, bad); err == nil {
			t.Errorf("pack %q (cap %s) accepted severity %s", id, p.SeverityCap, above)
		}
	}
}

func TestFindingsSchemaRejectsOutOfRangeConfidenceAndOverCap(t *testing.T) {
	reg := mustLoad(t)
	p, ok := reg.Pack("correctness")
	if !ok {
		t.Fatal("missing correctness")
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", 0.8, 1)); err != nil {
		t.Fatalf("valid 0.8: %v", err)
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", 0, 1)); err != nil {
		t.Fatalf("valid 0: %v", err)
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", 1, 1)); err != nil {
		t.Fatalf("valid 1: %v", err)
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", 7, 1)); err == nil {
		t.Fatal("confidence 7 must be rejected")
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", -1, 1)); err == nil {
		t.Fatal("confidence -1 must be rejected")
	}
	if err := llm.Validate(p.Schema, findingPayload(t, "major", 1.5, 1)); err == nil {
		t.Fatal("confidence 1.5 must be rejected")
	}
	cfg := config.Default()
	over := findingPayload(t, "major", 0.8, cfg.Review.MaxFindingsPerFile+1)
	if err := llm.Validate(p.Schema, over); err == nil {
		t.Fatalf("findings length %d must be rejected (max_findings_per_file=%d)", cfg.Review.MaxFindingsPerFile+1, cfg.Review.MaxFindingsPerFile)
	}
	atCap := findingPayload(t, "major", 0.8, cfg.Review.MaxFindingsPerFile)
	if err := llm.Validate(p.Schema, atCap); err != nil {
		t.Fatalf("findings length at cap: %v", err)
	}
}

func overlayMapFS(extra fstest.MapFS) fstest.MapFS {
	m := fstest.MapFS{
		"schema/findings.json": &fstest.MapFile{Data: []byte(`{
			"type":"object",
			"properties":{"findings":{"type":"array","items":{"type":"object","properties":{
				"title":{"type":"string"},
				"description":{"type":"string"},
				"severity":{"type":"string","enum":["info","minor","major","critical","blocker"]},
				"confidence":{"type":"number"},
				"path":{"type":"string"},
				"start_line":{"type":"integer"},
				"end_line":{"type":"integer"},
				"evidence":{"type":"array","items":{"type":"object","properties":{
					"path":{"type":"string"},"start_line":{"type":"integer"},
					"end_line":{"type":"integer"},"snippet":{"type":"string"}
				},"required":["path","start_line","end_line","snippet"]}}
			},"required":["title","description","severity","confidence","path","start_line","end_line","evidence"]}}},
			"required":["findings"]
		}`)},
		"schema/triage.json":            &fstest.MapFile{Data: []byte(`{"type":"object","properties":{"classes":{"type":"array","items":{"type":"string"}}},"required":["classes"]}`)},
		"schema/critic.json":            &fstest.MapFile{Data: []byte(`{"type":"object","properties":{"verdict":{"type":"string","enum":["upheld","refuted","uncertain"]},"reason":{"type":"string"}},"required":["verdict","reason"]}`)},
		"schema/summary.json":           &fstest.MapFile{Data: []byte(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)},
		"templates/review_user.tmpl":    &fstest.MapFile{Data: []byte("{{.Path}}")},
		"templates/triage_system.tmpl":  &fstest.MapFile{Data: []byte("{{range .Classes}}{{.}} {{end}}")},
		"templates/triage_user.tmpl":    &fstest.MapFile{Data: []byte("{{.Path}}")},
		"templates/critic_system.tmpl":  &fstest.MapFile{Data: []byte("critic")},
		"templates/critic_user.tmpl":    &fstest.MapFile{Data: []byte("{{.Title}}")},
		"templates/summary_system.tmpl": &fstest.MapFile{Data: []byte("summary")},
		"templates/summary_user.tmpl":   &fstest.MapFile{Data: []byte("{{.Stats}}")},
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}
