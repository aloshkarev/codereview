package config

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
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
	Server    Server     `yaml:"server"`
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
	Triage             TriageConfig          `yaml:"triage"`
	Executor           ExecutorConfig        `yaml:"executor"`
	Verify             VerifyConfig          `yaml:"verify"`
	Aggregate          AggregateConfig       `yaml:"aggregate"`
	Architecture       ArchitectureConfig    `yaml:"architecture"`
}

// VerifyConfig is the T15 overlay. Pointers preserve omitted vs explicit zero
// (Task 10): a confidence floor of 0 and a proximity of 0 are operator choices.
type VerifyConfig struct {
	MaxConcurrency     *int      `yaml:"max_concurrency"`
	CriticTimeout      *Duration `yaml:"critic_timeout"`
	DedupProximity     *int      `yaml:"dedup_proximity"`
	KeepOnUnusable     *bool     `yaml:"keep_on_unusable"`
	UnconstrainedFloor *float64  `yaml:"unconstrained_floor"`
	MinConfidence      *float64  `yaml:"min_confidence"`
}

// TriageConfig is the T12 overlay. Pointers preserve omitted vs explicit zero
// (Task 10). This is not review.packs: disabling a class here skips the pass
// entirely; disabling concurrency.go still falls back to agnostic concurrency.
type TriageConfig struct {
	MaxPasses      *int                         `yaml:"max_passes"`
	ConsultModel   *bool                        `yaml:"consult_model"`
	MaxConcurrency *int                         `yaml:"max_concurrency"`
	Classes        map[string]TriageClassConfig `yaml:"classes"`
}

type TriageClassConfig struct {
	Enabled *bool `yaml:"enabled"`
}

// ExecutorConfig is the T14 overlay for the review-pass worker pool.
// Pointers preserve omitted vs explicit zero (Task 10). Distinct from
// triage.max_concurrency: these calls are long completions against one
// local vLLM instance. There is no pass-level retry field; internal/llm
// already retries transport and schema failures.
type ExecutorConfig struct {
	MaxConcurrency *int      `yaml:"max_concurrency"`
	PassTimeout    *Duration `yaml:"pass_timeout"`
}

const (
	DefaultTriageMaxPasses          = 80
	DefaultTriageMaxConcurrency     = 4
	DefaultExecutorMaxConcurrency   = 2
	DefaultExecutorPassTimeout      = 90 * time.Second
	DefaultVerifyMaxConcurrency     = 4
	DefaultVerifyCriticTimeout      = 60 * time.Second
	DefaultVerifyDedupProximity     = 2
	DefaultVerifyUnconstrainedFloor = 0.8
	DefaultArchitectureMaxDepth     = 2
	DefaultArchitectureMaxCallers   = 16
	DefaultArchitecturePassTimeout  = 90 * time.Second
	DefaultStoreBusyTimeout         = 5 * time.Second
	DefaultStorePruneMaxAge         = 720 * time.Hour
	DefaultStorePruneMaxOpenAge     = 720 * time.Hour
	DefaultServerAddr               = ":8080"
	DefaultServerSecretEnv          = "CREV_WEBHOOK_SECRET"
	DefaultServerWorkers            = 2
	DefaultServerQueueSize          = 32
	DefaultServerShutdownGrace      = 60 * time.Second
	DefaultServerJobTimeout         = 10 * time.Minute
)

func (t TriageConfig) PassCap() int {
	if t.MaxPasses == nil {
		return DefaultTriageMaxPasses
	}
	return *t.MaxPasses
}

func (t TriageConfig) ConsultEnabled() bool {
	if t.ConsultModel == nil {
		return true
	}
	return *t.ConsultModel
}

func (t TriageConfig) Concurrency() int {
	if t.MaxConcurrency == nil {
		return DefaultTriageMaxConcurrency
	}
	return *t.MaxConcurrency
}

func (e ExecutorConfig) Concurrency() int {
	if e.MaxConcurrency == nil {
		return DefaultExecutorMaxConcurrency
	}
	return *e.MaxConcurrency
}

func (e ExecutorConfig) Timeout() time.Duration {
	if e.PassTimeout == nil {
		return DefaultExecutorPassTimeout
	}
	return time.Duration(*e.PassTimeout)
}

func (v VerifyConfig) Concurrency() int {
	if v.MaxConcurrency == nil {
		return DefaultVerifyMaxConcurrency
	}
	return *v.MaxConcurrency
}

func (v VerifyConfig) Timeout() time.Duration {
	if v.CriticTimeout == nil {
		return DefaultVerifyCriticTimeout
	}
	return time.Duration(*v.CriticTimeout)
}

func (v VerifyConfig) Proximity() int {
	if v.DedupProximity == nil {
		return DefaultVerifyDedupProximity
	}
	return *v.DedupProximity
}

func (v VerifyConfig) KeepFindingOnUnusable() bool {
	if v.KeepOnUnusable == nil {
		return true
	}
	return *v.KeepOnUnusable
}

func (v VerifyConfig) UnconstrainedMin() float64 {
	if v.UnconstrainedFloor == nil {
		return DefaultVerifyUnconstrainedFloor
	}
	return *v.UnconstrainedFloor
}

// ConfidenceFloor returns the verify overlay when set (including explicit 0),
// otherwise the review-level floor passed in.
func (v VerifyConfig) ConfidenceFloor(reviewMin float64) float64 {
	if v.MinConfidence == nil {
		return reviewMin
	}
	return *v.MinConfidence
}

// AggregateConfig is the T16 overlay. Pointers preserve omitted vs explicit
// zero/false (Task 10). Caps stay on Review as ints: Default() plus YAML
// overlay already treats explicit 0 as "publish none".
type AggregateConfig struct {
	SummaryLLM     *bool `yaml:"summary_llm"`
	FailOnDegraded *bool `yaml:"fail_on_degraded"`
}

func (a AggregateConfig) SummaryEnabled() bool {
	if a.SummaryLLM == nil {
		return true
	}
	return *a.SummaryLLM
}

func (a AggregateConfig) FailWhenDegraded() bool {
	if a.FailOnDegraded == nil {
		return true
	}
	return *a.FailOnDegraded
}

// ArchitectureConfig is the T17 overlay. Pointers preserve omitted vs
// explicit zero (Task 10). An empty Layers list disables layering checks.
// Intra-layer imports are allowed by default; a layer need not list itself
// in MayDependOn.
type ArchitectureConfig struct {
	Enabled     *bool     `yaml:"enabled"`
	MaxDepth    *int      `yaml:"max_depth"`
	MaxCallers  *int      `yaml:"max_callers"`
	PassTimeout *Duration `yaml:"pass_timeout"`
	Layers      []Layer   `yaml:"layers"`
}

type Layer struct {
	Name        string   `yaml:"name"`
	Paths       []string `yaml:"paths"`
	MayDependOn []string `yaml:"may_depend_on"` // same-layer edges are allowed by default; listing self is optional
}

func (a ArchitectureConfig) EnabledPass() bool {
	if a.Enabled == nil {
		return true
	}
	return *a.Enabled
}

func (a ArchitectureConfig) Depth() int {
	if a.MaxDepth == nil {
		return DefaultArchitectureMaxDepth
	}
	return *a.MaxDepth
}

func (a ArchitectureConfig) CallerCap() int {
	if a.MaxCallers == nil {
		return DefaultArchitectureMaxCallers
	}
	return *a.MaxCallers
}

func (a ArchitectureConfig) Timeout() time.Duration {
	if a.PassTimeout == nil {
		return DefaultArchitecturePassTimeout
	}
	return time.Duration(*a.PassTimeout)
}

func (t TriageConfig) ClassEnabled(class string) bool {
	if t.Classes == nil {
		return true
	}
	ov, ok := t.Classes[class]
	if !ok || ov.Enabled == nil {
		return true
	}
	return *ov.Enabled
}

// PackConfig overlays an embedded rule pack. Pointers preserve the Task 1
// contract: an omitted field keeps the pack default; an explicit zero is
// distinct (enabled: false, min_confidence: 0).
type PackConfig struct {
	Enabled       *bool    `yaml:"enabled"`
	SeverityCap   *string  `yaml:"severity_cap"`
	MinConfidence *float64 `yaml:"min_confidence"`
}

// Publish is the T19 overlay. Pointers preserve omitted vs explicit zero
// (Task 10): omitted inline/summary/commit_status are on; explicit false is
// an operator choice. DryRun stays off unless set.
//
// InlineEnabled false suppresses creating and updating inline discussions.
// It does not abandon existing threads: findings still in the report stay
// open, findings gone from the report are still resolved, and new findings
// are listed on the summary note.
type Publish struct {
	Inline       *bool     `yaml:"inline"`
	Summary      *bool     `yaml:"summary"`
	CommitStatus *bool     `yaml:"commit_status"`
	DryRun       bool      `yaml:"dry_run"`
	Artifacts    Artifacts `yaml:"artifacts"`
}

// InlineEnabled reports whether new inline discussions may be created or
// updated. Explicit false does not abandon existing threads: gone findings
// are still resolved; still-present findings stay open and are listed on
// the summary note.
func (p Publish) InlineEnabled() bool {
	if p.Inline == nil {
		return true
	}
	return *p.Inline
}

func (p Publish) SummaryEnabled() bool {
	if p.Summary == nil {
		return true
	}
	return *p.Summary
}

func (p Publish) CommitStatusEnabled() bool {
	if p.CommitStatus == nil {
		return true
	}
	return *p.CommitStatus
}

type Artifacts struct {
	Dir               string `yaml:"dir"`
	CodeQuality       string `yaml:"codequality"`
	SAST              string `yaml:"sast"`
	Markdown          string `yaml:"markdown"`
	SASTSchemaVersion string `yaml:"sast_schema_version"`
}

// Store is the T18 overlay. Pointers preserve omitted vs explicit zero
// (Task 10): enabled: false and busy_timeout: 0s are operator choices
// (the latter is rejected). Omitted enabled is on; omitted timeouts use
// DefaultStoreBusyTimeout / DefaultStorePruneMaxAge.
type Store struct {
	Enabled     *bool       `yaml:"enabled"`
	Path        string      `yaml:"path"`
	BusyTimeout *Duration   `yaml:"busy_timeout"`
	Prune       PruneConfig `yaml:"prune"`
}

type PruneConfig struct {
	MaxAge     *Duration `yaml:"max_age"`
	MaxOpenAge *Duration `yaml:"max_open_age"`
}

func (s Store) EnabledStore() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

func (s Store) BusyWait() time.Duration {
	if s.BusyTimeout == nil {
		return DefaultStoreBusyTimeout
	}
	return time.Duration(*s.BusyTimeout)
}

func (s Store) PruneAge() time.Duration {
	if s.Prune.MaxAge == nil {
		return DefaultStorePruneMaxAge
	}
	return time.Duration(*s.Prune.MaxAge)
}

func (s Store) PruneOpenAge() time.Duration {
	if s.Prune.MaxOpenAge == nil {
		return DefaultStorePruneMaxOpenAge
	}
	return time.Duration(*s.Prune.MaxOpenAge)
}

// Server is the T21 overlay for `crev serve`. Pointers preserve omitted vs
// explicit zero (Task 10): workers: 0, queue_size: 0, shutdown_grace: 0s
// and job_timeout: 0s are rejected. Omitted values use the DefaultServer*
// constants. The webhook secret is never stored here; secret_token_env
// names the environment variable that holds it.
type Server struct {
	Addr           string    `yaml:"addr"`
	SecretTokenEnv string    `yaml:"secret_token_env"`
	Workers        *int      `yaml:"workers"`
	QueueSize      *int      `yaml:"queue_size"`
	ShutdownGrace  *Duration `yaml:"shutdown_grace"`
	JobTimeout     *Duration `yaml:"job_timeout"`
	// Projects maps a GitLab path_with_namespace to a local checkout.
	// A webhook for a project that is neither in this map nor equal to
	// gitlab.project is refused; it is never reviewed against cwd.
	Projects map[string]string `yaml:"projects"`
}

func (s Server) ListenAddr() string {
	if s.Addr == "" {
		return DefaultServerAddr
	}
	return s.Addr
}

func (s Server) SecretEnv() string {
	if s.SecretTokenEnv == "" {
		return DefaultServerSecretEnv
	}
	return s.SecretTokenEnv
}

func (s Server) WorkerCount() int {
	if s.Workers == nil {
		return DefaultServerWorkers
	}
	return *s.Workers
}

func (s Server) QueueCap() int {
	if s.QueueSize == nil {
		return DefaultServerQueueSize
	}
	return *s.QueueSize
}

func (s Server) Grace() time.Duration {
	if s.ShutdownGrace == nil {
		return DefaultServerShutdownGrace
	}
	return time.Duration(*s.ShutdownGrace)
}

func (s Server) Timeout() time.Duration {
	if s.JobTimeout == nil {
		return DefaultServerJobTimeout
	}
	return time.Duration(*s.JobTimeout)
}

// WorstCaseReviewBudget is the hang-kill ceiling implied by triage pass
// cap, executor concurrency and the architecture/verify timeouts. A
// server.job_timeout below this will abort a pathological merge request
// rather than let every pass finish. It is a hang-kill, not a promise
// that every review completes.
func (c *Config) WorstCaseReviewBudget() time.Duration {
	if c == nil {
		return 0
	}
	passes := c.Review.Triage.PassCap()
	conc := c.Review.Executor.Concurrency()
	if conc < 1 {
		conc = 1
	}
	waves := passes / conc
	if passes%conc != 0 {
		waves++
	}
	return time.Duration(waves)*c.Review.Executor.Timeout() + c.Review.Architecture.Timeout() + c.Review.Verify.Timeout()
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
// KnownRiskClasses is the closed taxonomy used by triage.classes.
// A pack identifier such as concurrency.go is not a risk class.
func KnownRiskClasses() []string {
	return append([]string(nil), defaultPasses...)
}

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
		"architecture",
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
	if err := c.validateGitLabURL(); err != nil {
		return err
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
	if c.Review.MaxFindingsPerFile < 0 {
		return fmt.Errorf("review.max_findings_per_file: must be >= 0")
	}
	if c.Review.MaxFindingsTotal < 0 {
		return fmt.Errorf("review.max_findings_total: must be >= 0")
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
	if err := c.validateTriage(); err != nil {
		return err
	}
	if err := c.validateExecutor(); err != nil {
		return err
	}
	if err := c.validateVerify(); err != nil {
		return err
	}
	if err := c.validateAggregate(); err != nil {
		return err
	}
	if err := c.validateArchitecture(); err != nil {
		return err
	}
	if err := c.validateStore(); err != nil {
		return err
	}
	if err := c.validateServer(); err != nil {
		return err
	}
	return nil
}

// validateGitLabURL accepts an empty URL so a local `--diff` run does not
// need a GitLab instance. A non-empty value must still be an absolute
// http(s) URL. `--mr` calls RequireGitLabURL.
func (c *Config) validateGitLabURL() error {
	if c.GitLab.URL == "" {
		return nil
	}
	if !absoluteHTTPURL(c.GitLab.URL) {
		return fmt.Errorf("gitlab.url: must be an absolute http or https URL")
	}
	return nil
}

// RequireGitLabURL is the `--mr` / publish check. Validate does not
// require gitlab.url because a local `--diff` run never reads it.
func (c *Config) RequireGitLabURL() error {
	if c.GitLab.URL == "" {
		return fmt.Errorf("gitlab.url: must not be empty")
	}
	return c.validateGitLabURL()
}

func (c *Config) validateStore() error {
	if c.Store.EnabledStore() && c.Store.Path == "" {
		return fmt.Errorf("store.path: must not be empty")
	}
	if c.Store.BusyTimeout != nil && *c.Store.BusyTimeout <= 0 {
		return fmt.Errorf("store.busy_timeout: must be positive")
	}
	if c.Store.Prune.MaxAge != nil && *c.Store.Prune.MaxAge <= 0 {
		return fmt.Errorf("store.prune.max_age: must be positive")
	}
	if c.Store.Prune.MaxOpenAge != nil && *c.Store.Prune.MaxOpenAge <= 0 {
		return fmt.Errorf("store.prune.max_open_age: must be positive")
	}
	return nil
}

func (c *Config) validateServer() error {
	if c.Server.Addr != "" {
		if _, _, err := net.SplitHostPort(c.Server.Addr); err != nil {
			return fmt.Errorf("server.addr: must be a host:port address")
		}
	}
	if c.Server.Workers != nil && *c.Server.Workers <= 0 {
		return fmt.Errorf("server.workers: must be positive")
	}
	if c.Server.QueueSize != nil && *c.Server.QueueSize <= 0 {
		return fmt.Errorf("server.queue_size: must be positive")
	}
	if c.Server.ShutdownGrace != nil && *c.Server.ShutdownGrace <= 0 {
		return fmt.Errorf("server.shutdown_grace: must be positive")
	}
	if c.Server.JobTimeout != nil && *c.Server.JobTimeout <= 0 {
		return fmt.Errorf("server.job_timeout: must be positive")
	}
	for project, root := range c.Server.Projects {
		if strings.TrimSpace(project) == "" {
			return fmt.Errorf("server.projects: empty project path")
		}
		if strings.Contains(project, "..") || strings.Contains(project, "://") || strings.Contains(project, `\`) {
			return fmt.Errorf("server.projects: invalid project path %q", project)
		}
		if strings.TrimSpace(root) == "" {
			return fmt.Errorf("server.projects[%s]: checkout path must not be empty", project)
		}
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

func (c *Config) validateTriage() error {
	t := c.Review.Triage
	if t.MaxPasses != nil && *t.MaxPasses <= 0 {
		return fmt.Errorf("review.triage.max_passes: must be positive")
	}
	if t.MaxConcurrency != nil && *t.MaxConcurrency <= 0 {
		return fmt.Errorf("review.triage.max_concurrency: must be positive")
	}
	known := make(map[string]struct{}, len(defaultPasses))
	for _, id := range defaultPasses {
		known[id] = struct{}{}
	}
	ids := make([]string, 0, len(t.Classes))
	for id := range t.Classes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if id == "" {
			return fmt.Errorf("review.triage.classes: empty identifier")
		}
		if _, ok := known[id]; !ok {
			return fmt.Errorf("review.triage.classes: unknown risk class %q", id)
		}
	}
	return nil
}

func (c *Config) validateExecutor() error {
	e := c.Review.Executor
	if e.MaxConcurrency != nil && *e.MaxConcurrency <= 0 {
		return fmt.Errorf("review.executor.max_concurrency: must be positive")
	}
	if e.PassTimeout != nil && *e.PassTimeout <= 0 {
		return fmt.Errorf("review.executor.pass_timeout: must be positive")
	}
	return nil
}

func (c *Config) validateVerify() error {
	v := c.Review.Verify
	if v.MaxConcurrency != nil && *v.MaxConcurrency <= 0 {
		return fmt.Errorf("review.verify.max_concurrency: must be positive")
	}
	if v.CriticTimeout != nil && *v.CriticTimeout <= 0 {
		return fmt.Errorf("review.verify.critic_timeout: must be positive")
	}
	if v.DedupProximity != nil && *v.DedupProximity < 0 {
		return fmt.Errorf("review.verify.dedup_proximity: must be >= 0")
	}
	if v.UnconstrainedFloor != nil && (*v.UnconstrainedFloor < 0 || *v.UnconstrainedFloor > 1) {
		return fmt.Errorf("review.verify.unconstrained_floor: must be in [0,1]")
	}
	if v.MinConfidence != nil && (*v.MinConfidence < 0 || *v.MinConfidence > 1) {
		return fmt.Errorf("review.verify.min_confidence: must be in [0,1]")
	}
	return nil
}

func (c *Config) validateAggregate() error {
	return nil
}

func (c *Config) validateArchitecture() error {
	a := c.Review.Architecture
	if a.MaxDepth != nil && *a.MaxDepth <= 0 {
		return fmt.Errorf("review.architecture.max_depth: must be positive")
	}
	if a.MaxCallers != nil && *a.MaxCallers <= 0 {
		return fmt.Errorf("review.architecture.max_callers: must be positive")
	}
	if a.PassTimeout != nil && *a.PassTimeout <= 0 {
		return fmt.Errorf("review.architecture.pass_timeout: must be positive")
	}
	names := make(map[string]int, len(a.Layers))
	for i, layer := range a.Layers {
		if layer.Name == "" {
			return fmt.Errorf("review.architecture.layers[%d].name: must not be empty", i)
		}
		if prev, dup := names[layer.Name]; dup {
			return fmt.Errorf("review.architecture.layers[%d].name: duplicate name %q (also layers[%d])", i, layer.Name, prev)
		}
		names[layer.Name] = i
		if len(layer.Paths) == 0 {
			return fmt.Errorf("review.architecture.layers[%d].paths: must not be empty", i)
		}
		for j, p := range layer.Paths {
			if strings.TrimSpace(p) == "" {
				return fmt.Errorf("review.architecture.layers[%d].paths[%d]: must not be empty", i, j)
			}
		}
	}
	for i, layer := range a.Layers {
		for _, dep := range layer.MayDependOn {
			if _, ok := names[dep]; !ok {
				return fmt.Errorf("review.architecture.layers[%d].may_depend_on: unknown layer %q", i, dep)
			}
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
