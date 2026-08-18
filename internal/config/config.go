package config

import (
	"fmt"
	"net/url"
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
	Roles            map[string]RoleConfig `yaml:"roles"`
}

type StructuredOutputMode string

const (
	StructuredOutputJSONSchema StructuredOutputMode = "json_schema"
	StructuredOutputVLLM       StructuredOutputMode = "vllm_structured_outputs"
	StructuredOutputNone       StructuredOutputMode = "none"
)

type RoleConfig struct {
	Model       string  `yaml:"model"`
	Temperature float64 `yaml:"temperature"`
	MaxTokens   int     `yaml:"max_tokens"`
	Seed        *int    `yaml:"seed"`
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
	Type    string   `yaml:"type"`
	Name    string   `yaml:"name"`
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
	WorkDir string   `yaml:"cwd"`
	Tools   []string `yaml:"tools"`
	Timeout Duration `yaml:"timeout"`
	Enabled bool     `yaml:"enabled"`
}

type Review struct {
	MaxFindingsPerFile int      `yaml:"max_findings_per_file"`
	MaxFindingsTotal   int      `yaml:"max_findings_total"`
	MinConfidence      float64  `yaml:"min_confidence"`
	FailOn             string   `yaml:"fail_on"`
	Passes             []string `yaml:"passes"`
	CriticEnabled      bool     `yaml:"critic_enabled"`
	MaxFilesReviewed   int      `yaml:"max_files_reviewed"`
	MaxHunkLines       int      `yaml:"max_hunk_lines"`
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

var validFailOn = map[string]struct{}{
	"none":     {},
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

func (c *Config) applyDefaults() {
	if c.GitLab.TokenEnv == "" {
		c.GitLab.TokenEnv = "CREV_GITLAB_TOKEN"
	}
	if c.GitLab.Timeout == 0 {
		c.GitLab.Timeout = Duration(30 * time.Second)
	}
	if c.LLM.APIKeyEnv == "" {
		c.LLM.APIKeyEnv = "CREV_LLM_API_KEY"
	}
	if c.LLM.Timeout == 0 {
		c.LLM.Timeout = Duration(120 * time.Second)
	}
	if c.LLM.StructuredOutput == "" {
		c.LLM.StructuredOutput = StructuredOutputJSONSchema
	}
	if c.LLM.MaxRetries == 0 {
		c.LLM.MaxRetries = 2
	}
	if c.Context.MaxTokens == 0 {
		c.Context.MaxTokens = 6000
	}
	if c.Review.MaxFindingsPerFile == 0 {
		c.Review.MaxFindingsPerFile = 5
	}
	if c.Review.MaxFindingsTotal == 0 {
		c.Review.MaxFindingsTotal = 25
	}
	if c.Review.MinConfidence == 0 {
		c.Review.MinConfidence = 0.6
	}
	if c.Review.FailOn == "" {
		c.Review.FailOn = "critical"
	}
	if !c.Review.CriticEnabled {
		c.Review.CriticEnabled = true
	}
	if c.Review.MaxFilesReviewed == 0 {
		c.Review.MaxFilesReviewed = 50
	}
	if c.Review.MaxHunkLines == 0 {
		c.Review.MaxHunkLines = 400
	}
	if len(c.Review.Passes) == 0 {
		c.Review.Passes = append([]string(nil), defaultPasses...)
	}
	if c.Publish.Artifacts.Dir == "" {
		c.Publish.Artifacts.Dir = "."
	}
	if c.Publish.Artifacts.CodeQuality == "" {
		c.Publish.Artifacts.CodeQuality = "gl-code-quality-report.json"
	}
	if c.Publish.Artifacts.SAST == "" {
		c.Publish.Artifacts.SAST = "gl-crev-sast-report.json"
	}
	if c.Publish.Artifacts.Markdown == "" {
		c.Publish.Artifacts.Markdown = "crev-report.md"
	}
	if c.Publish.Artifacts.SASTSchemaVersion == "" {
		c.Publish.Artifacts.SASTSchemaVersion = "15.2.1"
	}
	if c.Store.Path == "" {
		c.Store.Path = ".crev/state.db"
	}
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
	if c.Log.Format == "" {
		c.Log.Format = "text"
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
	if _, ok := validStructuredOutput[c.LLM.StructuredOutput]; !ok {
		return fmt.Errorf("llm.structured_output: unknown value %q", c.LLM.StructuredOutput)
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
