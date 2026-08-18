package config

import (
	"fmt"
	"net/url"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that unmarshals YAML strings such as "30s" and "2m".
// yaml.v3 does not unmarshal time.Duration from a string by default.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var raw string
	if err := value.Decode(&raw); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

type Config struct {
	GitLab    GitLab     `yaml:"gitlab"`
	LLM       LLM        `yaml:"llm"`
	Analyzers []Analyzer `yaml:"analyzers"`
	Context   Context    `yaml:"context"`
	Review    Review     `yaml:"review"`
	Publish   Publish    `yaml:"publish"`
	Store     Store      `yaml:"store"`
	Log       Log        `yaml:"log"`
}

type GitLab struct {
	URL                string   `yaml:"url"`
	TokenEnv           string   `yaml:"token_env"`
	Project            string   `yaml:"project"`
	InsecureSkipVerify bool     `yaml:"insecure_skip_verify"`
	Timeout            Duration `yaml:"timeout"`
}

type LLM struct {
	BaseURL          string                `yaml:"base_url"`
	APIKeyEnv        string                `yaml:"api_key_env"`
	Timeout          Duration              `yaml:"timeout"`
	StructuredOutput StructuredOutputMode  `yaml:"structured_output"`
	MaxRetries       int                   `yaml:"max_retries"`
	DefaultRole      string                `yaml:"default_role"`
	InitialBackoff   *Duration             `yaml:"initial_backoff"`
	MaxBackoff       *Duration             `yaml:"max_backoff"`
	SchemaRetries    *int                  `yaml:"schema_retries"`
	Roles            map[string]RoleConfig `yaml:"roles"`
}

type StructuredOutputMode string

const (
	StructuredOutputJSONSchema StructuredOutputMode = "json_schema"
	StructuredOutputVLLM       StructuredOutputMode = "vllm_structured_outputs"
	StructuredOutputNone       StructuredOutputMode = "none"
)

type RoleConfig struct {
	Model       string   `yaml:"model"`
	Temperature float64  `yaml:"temperature"`
	MaxTokens   int      `yaml:"max_tokens"`
	Seed        *int     `yaml:"seed"`
	TopP        *float64 `yaml:"top_p"`
}

type Analyzer struct {
	Name      string   `yaml:"name"`
	Command   string   `yaml:"command"`
	Args      []string `yaml:"args"`
	Languages []string `yaml:"languages"`
	Format    string   `yaml:"format"`
	Timeout   Duration `yaml:"timeout"`
	Optional  bool     `yaml:"optional"`
	Env       []string `yaml:"env"`
	WorkDir   string   `yaml:"work_dir"`
}

type Context struct {
	MaxTokens int               `yaml:"max_tokens"`
	Providers []ContextProvider `yaml:"providers"`
}

type ContextProvider struct {
	Type           string            `yaml:"type"`
	Name           string            `yaml:"name"`
	Command        string            `yaml:"command"`
	Args           []string          `yaml:"args"`
	WorkDir        string            `yaml:"cwd"`
	Env            map[string]string `yaml:"env"`
	Tools          []string          `yaml:"tools"`
	Timeout        Duration          `yaml:"timeout"`
	StartupTimeout *Duration         `yaml:"startup_timeout"`
	CallTimeout    *Duration         `yaml:"call_timeout"`
	Mapping        map[string]string `yaml:"mapping"`
	Enabled        bool              `yaml:"enabled"`
}

type Review struct {
	MaxFindingsPerFile int                   `yaml:"max_findings_per_file"`
	MaxFindingsTotal   int                   `yaml:"max_findings_total"`
	MinConfidence      float64               `yaml:"min_confidence"`
	FailOn             string                `yaml:"fail_on"`
	Passes             []string              `yaml:"passes"`
	CriticEnabled      bool                  `yaml:"critic_enabled"`
	MaxFilesReviewed   int                   `yaml:"max_files_reviewed"`
	MaxHunkLines       int                   `yaml:"max_hunk_lines"`
	Packs              map[string]PackConfig `yaml:"packs"`
}

// PackConfig overlays an embedded rule pack. Pointers preserve the Task 1
// contract: an omitted field keeps the pack default; an explicit zero is
// distinct (enabled: false, min_confidence: 0).
type PackConfig struct {
	Enabled       *bool    `yaml:"enabled"`
	SeverityCap   *string  `yaml:"severity_cap"`
	MinConfidence *float64 `yaml:"min_confidence"`
}

type Publish struct {
	Inline       bool      `yaml:"inline"`
	Summary      bool      `yaml:"summary"`
	CommitStatus bool      `yaml:"commit_status"`
	DryRun       bool      `yaml:"dry_run"`
	Artifacts    Artifacts `yaml:"artifacts"`
}

type Artifacts struct {
	Dir               string `yaml:"dir"`
	CodeQuality       string `yaml:"codequality"`
	SAST              string `yaml:"sast"`
	Markdown          string `yaml:"markdown"`
	SASTSchemaVersion string `yaml:"sast_schema_version"`
}

type Store struct {
	Path string `yaml:"path"`
}

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

var defaultPasses = []string{
	"correctness",
	"concurrency",
	"memory",
	"error_handling",
	"security",
	"api_contract",
	"resource",
	"performance",
}

// KnownPackIdentifiers is the closed set of embedded rule-pack IDs.
// internal/rules tests that the registry matches this list exactly so a typo
// in review.packs is rejected at Load instead of silently ignored.
func KnownPackIdentifiers() []string {
	return []string{
		"correctness",
		"concurrency",
		"concurrency.go",
		"concurrency.rust",
		"memory",
		"memory.c",
		"memory.cpp",
		"memory.rust",
		"error_handling",
		"security",
		"api_contract",
		"resource",
		"performance",
	}
}

var validFailOn = map[string]struct{}{
	"none":     {},
	"info":     {},
	"minor":    {},
	"major":    {},
	"critical": {},
	"blocker":  {},
}

var validSeverity = map[string]struct{}{
	"info":     {},
	"minor":    {},
	"major":    {},
	"critical": {},
	"blocker":  {},
}

var validStructuredOutput = map[StructuredOutputMode]struct{}{
	StructuredOutputJSONSchema: {},
	StructuredOutputVLLM:       {},
	StructuredOutputNone:       {},
}

// MaxTemperature is the inclusive upper bound for llm.roles.*.temperature.
// It matches the OpenAI sampling range documented for chat completions.
const MaxTemperature = 2.0

const defaultLLMModel = "Qwen2.5-Coder-14B-Instruct"

func defaultLLMRoles() map[string]RoleConfig {
	return map[string]RoleConfig{
		"triage":       defaultRole(defaultLLMModel, 0, 1024, 1),
		"review":       defaultRole(defaultLLMModel, 0, 4096, 1),
		"critic":       defaultRole(defaultLLMModel, 0, 2048, 1),
		"architecture": defaultRole(defaultLLMModel, 0, 4096, 1),
		"summary":      defaultRole(defaultLLMModel, 0, 2048, 1),
	}
}

func defaultRole(model string, temperature float64, maxTokens, seed int) RoleConfig {
	s := seed
	return RoleConfig{
		Model:       model,
		Temperature: temperature,
		MaxTokens:   maxTokens,
		Seed:        &s,
	}
}

// Default returns a Config with every documented product default. Unmarshal
// YAML on top of this value so explicit zeros in the document win over defaults.
func Default() Config {
	return Config{
		GitLab: GitLab{
			TokenEnv: "CREV_GITLAB_TOKEN",
			Timeout:  Duration(30 * time.Second),
		},
		LLM: LLM{
			APIKeyEnv:        "CREV_LLM_API_KEY",
			Timeout:          Duration(120 * time.Second),
			StructuredOutput: StructuredOutputJSONSchema,
			MaxRetries:       2,
			DefaultRole:      "review",
			Roles:            defaultLLMRoles(),
		},
		Context: Context{
			MaxTokens: 6000,
		},
		Review: Review{
			MaxFindingsPerFile: 5,
			MaxFindingsTotal:   25,
			MinConfidence:      0.6,
			FailOn:             "critical",
			Passes:             append([]string(nil), defaultPasses...),
			CriticEnabled:      true,
			MaxFilesReviewed:   50,
			MaxHunkLines:       400,
		},
		Publish: Publish{
			Artifacts: Artifacts{
				Dir:               ".",
				CodeQuality:       "gl-code-quality-report.json",
				SAST:              "gl-crev-sast-report.json",
				Markdown:          "crev-report.md",
				SASTSchemaVersion: "15.2.1",
			},
		},
		Store: Store{
			Path: ".crev/state.db",
		},
		Log: Log{
			Level:  "info",
			Format: "text",
		},
	}
}

func (c *Config) GitLabToken(getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	return getenv(c.GitLab.TokenEnv)
}

func (c *Config) LLMAPIKey(getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	return getenv(c.LLM.APIKeyEnv)
}

func (c *Config) Validate() error {
	if c.GitLab.URL == "" {
		return fmt.Errorf("gitlab.url: must not be empty")
	}
	if !absoluteHTTPURL(c.GitLab.URL) {
		return fmt.Errorf("gitlab.url: must be an absolute http or https URL")
	}
	if c.LLM.BaseURL == "" {
		return fmt.Errorf("llm.base_url: must not be empty")
	}
	if !absoluteHTTPURL(c.LLM.BaseURL) {
		return fmt.Errorf("llm.base_url: must be an absolute http or https URL")
	}
	if c.LLM.Timeout <= 0 {
		return fmt.Errorf("llm.timeout: must be positive")
	}
	if c.LLM.InitialBackoff != nil && *c.LLM.InitialBackoff <= 0 {
		return fmt.Errorf("llm.initial_backoff: must be positive")
	}
	if c.LLM.MaxBackoff != nil && *c.LLM.MaxBackoff <= 0 {
		return fmt.Errorf("llm.max_backoff: must be positive")
	}
	if c.LLM.SchemaRetries != nil && *c.LLM.SchemaRetries <= 0 {
		return fmt.Errorf("llm.schema_retries: must be positive")
	}
	if _, ok := validStructuredOutput[c.LLM.StructuredOutput]; !ok {
		return fmt.Errorf("llm.structured_output: unknown value %q", c.LLM.StructuredOutput)
	}
	for name, role := range c.LLM.Roles {
		if role.Model == "" {
			return fmt.Errorf("llm.roles.%s.model: must not be empty", name)
		}
		if role.Temperature < 0 || role.Temperature > MaxTemperature {
			return fmt.Errorf("llm.roles.%s.temperature: must be in [0,%g]", name, MaxTemperature)
		}
	}
	if c.Review.MinConfidence < 0 || c.Review.MinConfidence > 1 {
		return fmt.Errorf("review.min_confidence: must be in [0,1]")
	}
	if _, ok := validFailOn[c.Review.FailOn]; !ok {
		return fmt.Errorf("review.fail_on: unknown value %q", c.Review.FailOn)
	}
	seen := make(map[string]int, len(c.Analyzers))
	for i, a := range c.Analyzers {
		if a.Name == "" {
			return fmt.Errorf("analyzers[%d].name: must not be empty", i)
		}
		if a.Command == "" {
			return fmt.Errorf("analyzers[%d].command: must not be empty", i)
		}
		if prev, dup := seen[a.Name]; dup {
			return fmt.Errorf("analyzers[%d].name: duplicate name %q (also analyzers[%d])", i, a.Name, prev)
		}
		seen[a.Name] = i
	}
	for i, p := range c.Context.Providers {
		if err := validateContextProvider(i, p); err != nil {
			return err
		}
	}
	if err := c.validatePacks(); err != nil {
		return err
	}
	return nil
}

func (c *Config) validatePacks() error {
	known := make(map[string]struct{}, 16)
	for _, id := range KnownPackIdentifiers() {
		known[id] = struct{}{}
	}
	ids := make([]string, 0, len(c.Review.Packs))
	for id := range c.Review.Packs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ov := c.Review.Packs[id]
		if id == "" {
			return fmt.Errorf("review.packs: empty identifier")
		}
		if _, ok := known[id]; !ok {
			return fmt.Errorf("review.packs: unknown pack identifier %q", id)
		}
		if ov.SeverityCap != nil {
			if _, ok := validSeverity[*ov.SeverityCap]; !ok {
				return fmt.Errorf("review.packs.%s.severity_cap: unknown value %q", id, *ov.SeverityCap)
			}
		}
		if ov.MinConfidence != nil && (*ov.MinConfidence < 0 || *ov.MinConfidence > 1) {
			return fmt.Errorf("review.packs.%s.min_confidence: must be in [0,1]", id)
		}
	}
	return nil
}

func validateContextProvider(i int, p ContextProvider) error {
	prefix := fmt.Sprintf("context.providers[%d]", i)
	if p.Name == "" {
		return fmt.Errorf("%s.name: must not be empty", prefix)
	}
	if p.Type == "mcp" && p.Command == "" {
		return fmt.Errorf("%s.command: must not be empty", prefix)
	}
	if p.Timeout < 0 {
		return fmt.Errorf("%s.timeout: must be positive", prefix)
	}
	if p.StartupTimeout != nil && *p.StartupTimeout <= 0 {
		return fmt.Errorf("%s.startup_timeout: must be positive", prefix)
	}
	if p.CallTimeout != nil && *p.CallTimeout <= 0 {
		return fmt.Errorf("%s.call_timeout: must be positive", prefix)
	}
	allowed := make(map[string]struct{}, len(p.Tools))
	for _, t := range p.Tools {
		allowed[t] = struct{}{}
	}
	for kind, tool := range p.Mapping {
		if _, ok := allowed[tool]; !ok {
			return fmt.Errorf("%s.mapping[%s]: tool %q is not on the allowlist", prefix, kind, tool)
		}
	}
	return nil
}

func absoluteHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return u.Host != ""
}
