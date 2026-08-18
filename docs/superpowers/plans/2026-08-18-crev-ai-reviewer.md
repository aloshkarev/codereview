# crev AI Code Review Agent Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build `crev`, a Go binary that reviews a GitLab merge request diff with a multi-stage, evidence-verified pipeline and publishes inline discussions, a summary note, a commit status and CI report artifacts.

**Architecture:** Seven pipeline stages (ingest, deterministic analysis, context, triage, review passes, verification, aggregation) feeding a publisher. Deterministic analyzers produce facts; the LLM is used only where they are blind; every LLM finding must pass mechanical grounding and an adversarial critic before publication.

**Tech Stack:** Go 1.26, `gitlab.com/gitlab-org/api/client-go/v2`, `github.com/tree-sitter/go-tree-sitter` with C/C++/Rust/Go/Python grammars, `github.com/modelcontextprotocol/go-sdk`, `modernc.org/sqlite`, `gopkg.in/yaml.v3`, `github.com/spf13/cobra`, stdlib `log/slog` and `net/http`.

## Global Constraints

- Module path is exactly `gitlab.local/tools/codereview`. Binary name is exactly `crev`.
- Go version directive in `go.mod` is exactly `go 1.26`.
- Repository root is `/run/media/alex/artefacts/projects/open/codereview`. All work happens on branch `feat/crev-v1`.
- `CGO_ENABLED=1` is required (tree-sitter). Never add a build tag that silently disables tree-sitter support.
- Public identifiers use Go naming conventions; `gofmt` clean; `go vet ./...` clean.
- Every package must compile and every test must pass with **no external analyzer binaries installed**. cppcheck, semgrep, ruff, mypy, staticcheck and golangci-lint are absent from the development machine: tests must use recorded tool output, never invoke the tool.
- No test performs LLM inference or network I/O to a real host. Use `httptest` and fake clients.
- Code Quality report severity values are exactly `info`, `minor`, `major`, `critical`, `blocker`.
- Code Quality `location.path` is repository-relative with no `./` prefix, and the emitted JSON must not contain a byte order mark.
- GitLab discussion position fields are exactly `base_sha`, `start_sha`, `head_sha`, `old_path`, `new_path`, `position_type`, `new_line`, `old_line`. For an added line send `new_line` and omit `old_line`. For a removed line send `old_line` and omit `new_line`.
- Default SAST schema version string is `15.2.1` and it must be configurable.
- Never log or embed the GitLab token, the LLM API key, or file contents of files outside the repository.
- Errors are wrapped with `fmt.Errorf("...: %w", err)`. Never discard an error silently; a deliberately ignored error needs a one-line comment saying why.
- Comments explain constraints and intent only. Do not narrate what the next line does.
- Commit messages use Conventional Commits (`feat:`, `fix:`, `test:`, `refactor:`, `docs:`, `chore:`).
- All user-facing strings, log messages, identifiers and code comments are in English. Documentation in `docs/` may be Russian only where an existing file already is.

---

### Task 1: Repository scaffold, configuration and version command

**Files:**
- Create: `go.mod`, `Makefile`, `.gitignore`, `.golangci.yml`, `.gitlab-ci.yml`
- Create: `cmd/crev/main.go`
- Create: `internal/config/config.go`, `internal/config/load.go`, `internal/config/env.go`
- Create: `internal/config/config_test.go`, `internal/config/load_test.go`
- Create: `internal/version/version.go`
- Create: `configs/crev.yaml`
- Create: `internal/obs/log.go`

**Interfaces:**
- Produces: `config.Config` and `config.Load(path string) (*Config, error)`; `config.LoadWithEnv(path string, getenv func(string) string) (*Config, error)`; `version.Version`, `version.Commit`, `version.String() string`; `obs.NewLogger(level string, format string) *slog.Logger`.
- Consumes: nothing.

- [ ] **Step 1: Initialise the module and tooling**

```bash
cd /run/media/alex/artefacts/projects/open/codereview
go mod init gitlab.local/tools/codereview
```

`go.mod` must declare `go 1.26`.

`Makefile` targets: `build` (`CGO_ENABLED=1 go build -ldflags "-X gitlab.local/tools/codereview/internal/version.Version=$(VERSION) -X gitlab.local/tools/codereview/internal/version.Commit=$(COMMIT)" -o bin/crev ./cmd/crev`), `test` (`go test ./...`), `lint` (`gofmt -l . && go vet ./...`), `tidy`, `clean`. `VERSION` defaults to `0.1.0-dev`, `COMMIT` to `$(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)`.

`.gitignore` must ignore `bin/`, `.crev/`, `*.db`, `.superpowers/`, `gl-*-report.json`.

`.golangci.yml` enables `errcheck`, `govet`, `ineffassign`, `staticcheck`, `unused`, `misspell`, `revive`. It is configuration only; `golangci-lint` is not installed and must not be invoked by `make lint` or by tests.

`.gitlab-ci.yml` runs `make lint` and `make test` in a `golang:1.26` image with `CGO_ENABLED=1`.

- [ ] **Step 2: Write the failing config test**

`internal/config/load_test.go` must cover, using `t.TempDir()` and files written by the test:

1. `Load` on a minimal valid YAML returns the parsed config and applies documented defaults.
2. `Load` on a file that does not exist returns an error mentioning the path.
3. `Load` on malformed YAML returns an error.
4. Validation rejects: empty `gitlab.url`; a `gitlab.url` that does not parse as an absolute http/https URL; empty `llm.base_url`; `review.min_confidence` outside `[0,1]`; an unknown `review.fail_on` value; an unknown `llm.structured_output` value; an analyzer entry with an empty `name` or empty `command`; two analyzers with the same `name`.
5. `LoadWithEnv` overrides `gitlab.url` from `CREV_GITLAB_URL`, `llm.base_url` from `CREV_LLM_BASE_URL`, `review.min_confidence` from `CREV_REVIEW_MIN_CONFIDENCE`, `publish.dry_run` from `CREV_DRY_RUN`, and `store.path` from `CREV_STORE_PATH`.
6. `LoadWithEnv` returns an error when `CREV_REVIEW_MIN_CONFIDENCE` is not a float and when `CREV_DRY_RUN` is not a bool.
7. Tokens are never read from the YAML: `gitlab.token_env` names the environment variable, and `Config.GitLabToken(getenv)` returns its value; a config that sets a literal token field must not exist in the struct at all.

Run: `go test ./internal/config/ -v` — expected FAIL (package does not compile).

- [ ] **Step 3: Implement the config types**

`internal/config/config.go` defines exactly these types and defaults.

```go
package config

import "time"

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
	URL                string `yaml:"url"`
	TokenEnv           string `yaml:"token_env"`
	Project            string `yaml:"project"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"`
	Timeout            time.Duration `yaml:"timeout"`
}

type LLM struct {
	BaseURL          string                `yaml:"base_url"`
	APIKeyEnv        string                `yaml:"api_key_env"`
	Timeout          time.Duration         `yaml:"timeout"`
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
	Name      string        `yaml:"name"`
	Command   string        `yaml:"command"`
	Args      []string      `yaml:"args"`
	Languages []string      `yaml:"languages"`
	Format    string        `yaml:"format"`
	Timeout   time.Duration `yaml:"timeout"`
	Optional  bool          `yaml:"optional"`
	Env       []string      `yaml:"env"`
	WorkDir   string        `yaml:"work_dir"`
}

type Context struct {
	MaxTokens int                `yaml:"max_tokens"`
	Providers []ContextProvider  `yaml:"providers"`
}

type ContextProvider struct {
	Type    string        `yaml:"type"`
	Name    string        `yaml:"name"`
	Command string        `yaml:"command"`
	Args    []string      `yaml:"args"`
	WorkDir string        `yaml:"cwd"`
	Tools   []string      `yaml:"tools"`
	Timeout time.Duration `yaml:"timeout"`
	Enabled bool          `yaml:"enabled"`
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
```

Defaults applied when a field is zero: `GitLab.TokenEnv = "CREV_GITLAB_TOKEN"`, `GitLab.Timeout = 30s`, `LLM.APIKeyEnv = "CREV_LLM_API_KEY"`, `LLM.Timeout = 120s`, `LLM.StructuredOutput = json_schema`, `LLM.MaxRetries = 2`, `Context.MaxTokens = 6000`, `Review.MaxFindingsPerFile = 5`, `Review.MaxFindingsTotal = 25`, `Review.MinConfidence = 0.6`, `Review.FailOn = "critical"`, `Review.CriticEnabled = true`, `Review.MaxFilesReviewed = 50`, `Review.MaxHunkLines = 400`, `Publish.Artifacts.Dir = "."`, `Publish.Artifacts.CodeQuality = "gl-code-quality-report.json"`, `Publish.Artifacts.SAST = "gl-crev-sast-report.json"`, `Publish.Artifacts.Markdown = "crev-report.md"`, `Publish.Artifacts.SASTSchemaVersion = "15.2.1"`, `Store.Path = ".crev/state.db"`, `Log.Level = "info"`, `Log.Format = "text"`.

`Review.Passes` defaults to `["correctness","concurrency","memory","error_handling","security","api_contract","resource","performance"]`.

`Config.GitLabToken(getenv func(string) string) string` and `Config.LLMAPIKey(getenv func(string) string) string` read from the named environment variables.

`Config.Validate() error` implements the rules from Step 2 and returns an error whose message names the offending field path, for example `gitlab.url: must be an absolute http or https URL`.

- [ ] **Step 4: Implement loading and env overrides**

`Load` reads the file, unmarshals with `yaml.Unmarshal` using `yaml.v3`, applies defaults, then validates. `LoadWithEnv` applies env overrides between defaults and validation. Both wrap I/O and parse errors with the file path.

- [ ] **Step 5: Ship the reference config and logger**

`configs/crev.yaml` is a fully commented reference config with every field present and values suitable for a local vLLM at `http://127.0.0.1:8000/v1`, roles `triage`, `review`, `critic`, `summary`, and the eleven analyzer entries (clang-tidy, clang-format, cppcheck, clippy, rustfmt, go-vet, staticcheck, golangci-lint, ruff, mypy, semgrep) all marked `optional: true`. Analyzer `args` may contain the placeholder `{{.Files}}`, which a later task expands; document that in a comment.

`internal/obs/log.go` provides `NewLogger(level, format string) *slog.Logger` supporting levels `debug|info|warn|error` and formats `text|json`, defaulting to info/text on an unknown value without erroring.

- [ ] **Step 6: Implement the CLI skeleton**

`cmd/crev/main.go` uses `cobra` with a root command `crev` carrying a persistent `--config` flag (default `configs/crev.yaml`) and `--log-level`, plus one subcommand `version` printing `version.String()`. Unknown subcommands exit with status 2. Later tasks add `review`, `serve`, `doctor`, `report`.

- [ ] **Step 7: Run the tests and build**

Run: `go test ./... && CGO_ENABLED=1 go build ./... && go run ./cmd/crev version`
Expected: tests pass, build succeeds, version prints `crev 0.1.0-dev (unknown)` or similar.

- [ ] **Step 8: Commit**

```bash
git add -A
git commit -m "feat: scaffold crev module, configuration loader and CLI skeleton"
```

---

### Task 2: Core domain model and fingerprints

**Files:**
- Create: `internal/model/language.go`, `internal/model/severity.go`, `internal/model/change.go`, `internal/model/finding.go`, `internal/model/fingerprint.go`
- Create: `internal/model/severity_test.go`, `internal/model/change_test.go`, `internal/model/fingerprint_test.go`, `internal/model/language_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: the types listed below, plus `model.DetectLanguage(path string) Language`, `model.ComputeFingerprint(ruleID, path, code string) string`, `model.NormalizeCode(string) string`, `Severity.Rank() int`, `Severity.Valid() bool`, `model.ParseSeverity(string) (Severity, error)`, `FileChange.AddedNewLines() []int`, `FileChange.RemovedOldLines() []int`, `FileChange.HasNewLine(int) bool`, `FileChange.HunkForNewLine(int) (*Hunk, bool)`, `ChangeSet.FileByNewPath(string) (*FileChange, bool)`, `ChangeSet.TotalChangedLines() int`.

- [ ] **Step 1: Write the failing tests**

`severity_test.go`: `ParseSeverity` accepts the five valid values case-insensitively and rejects anything else; `Rank` orders `info < minor < major < critical < blocker`.

`language_test.go`: `DetectLanguage` maps `.c`→`LangC`; `.h`→`LangC`; `.cc`, `.cpp`, `.cxx`, `.hpp`, `.hh`, `.hxx`→`LangCPP`; `.rs`→`LangRust`; `.go`→`LangGo`; `.py`, `.pyi`→`LangPython`; anything else→`LangOther`. A `.h` file is ambiguous in reality; the documented rule is that `.h` maps to `LangC` and a later task may refine it using content, so the test asserts `LangC` and says why in a comment.

`change_test.go`: build a `FileChange` with two hunks by hand and assert `AddedNewLines`, `RemovedOldLines`, `HasNewLine`, and that `HunkForNewLine` returns the hunk containing a given new line and reports false for a line outside every hunk.

`fingerprint_test.go`:
- `NormalizeCode` collapses runs of whitespace to a single space, trims, and leaves string literals untouched.
- `ComputeFingerprint` is stable across calls, differs when any input differs, and is **independent of line numbers** — the same rule, path and code at different lines produce the same fingerprint.
- The returned value is 64 lowercase hex characters.

Run: `go test ./internal/model/ -v` — expected FAIL.

- [ ] **Step 2: Implement the types**

```go
package model

type Language string

const (
	LangC      Language = "c"
	LangCPP    Language = "cpp"
	LangRust   Language = "rust"
	LangGo     Language = "go"
	LangPython Language = "python"
	LangOther  Language = "other"
)

type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityMinor    Severity = "minor"
	SeverityMajor    Severity = "major"
	SeverityCritical Severity = "critical"
	SeverityBlocker  Severity = "blocker"
)

type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
	ChangeRenamed  ChangeKind = "renamed"
)

type LineKind uint8

const (
	LineContext LineKind = iota
	LineAdded
	LineRemoved
)

// Line is one diff line. OldLine and NewLine are 1-based; zero means the line
// does not exist on that side.
type Line struct {
	Kind    LineKind
	OldLine int
	NewLine int
	Text    string
}

type Hunk struct {
	Header   string
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Lines    []Line
}

type FileChange struct {
	OldPath   string
	NewPath   string
	Kind      ChangeKind
	Language  Language
	Binary    bool
	Generated bool
	Vendored  bool
	Hunks     []Hunk
}

type DiffRefs struct {
	BaseSHA  string
	StartSHA string
	HeadSHA  string
}

type ChangeSet struct {
	Source       string
	RepoRoot     string
	ProjectPath  string
	MRIID        int
	Title        string
	Description  string
	SourceBranch string
	TargetBranch string
	Refs         DiffRefs
	Files        []FileChange
}
```

```go
type Origin string

const (
	OriginAnalyzer Origin = "analyzer"
	OriginLLM      Origin = "llm"
)

// EvidenceSpan is a claim that Path lines StartLine..EndLine contain Snippet.
// Stage 5 verifies the claim mechanically.
type EvidenceSpan struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Snippet   string `json:"snippet"`
}

type Finding struct {
	RuleID      string
	Category    string
	Title       string
	Description string
	Severity    Severity
	Confidence  float64
	Origin      Origin
	Tool        string
	Path        string
	Line        int
	EndLine     int
	OldLine     int
	Evidence    []EvidenceSpan
	Suggestion  string
	CWE         string
	Fingerprint string
	Verified    bool
	VerifyNotes []string
}
```

`ComputeFingerprint` returns `hex.EncodeToString(sha256.Sum256([]byte(ruleID + "\x00" + path + "\x00" + NormalizeCode(code))))`.

- [ ] **Step 3: Run the tests**

Run: `go test ./internal/model/ -v` — expected PASS.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "feat: add core domain model, severities and stable fingerprints"
```

---

### Task 3: Local git diff ingest

**Files:**
- Create: `internal/vcs/gitdiff/parse.go`, `internal/vcs/gitdiff/ingest.go`, `internal/vcs/gitdiff/filter.go`
- Create: `internal/vcs/gitdiff/parse_test.go`, `internal/vcs/gitdiff/filter_test.go`, `internal/vcs/gitdiff/ingest_test.go`
- Create: `test/testdata/diffs/simple_go.diff`, `test/testdata/diffs/multi_lang.diff`, `test/testdata/diffs/rename.diff`, `test/testdata/diffs/binary.diff`, `test/testdata/diffs/new_file.diff`, `test/testdata/diffs/delete.diff`, `test/testdata/diffs/no_newline.diff`

**Interfaces:**
- Consumes: `model` types from Task 2.
- Produces: `gitdiff.ParseUnified(r io.Reader) ([]model.FileChange, error)`; `gitdiff.Ingest(ctx context.Context, repoRoot string, revRange string, opts Options) (*model.ChangeSet, error)`; `gitdiff.Options{IncludeGenerated, IncludeVendored bool; MaxFiles int}`; `gitdiff.IsVendored(path string) bool`; `gitdiff.IsGenerated(path string, head []byte) bool`.

- [ ] **Step 1: Create diff fixtures**

Hand-write the seven fixtures as literal unified diffs produced by `git diff -U3`. They must cover: a single Go file with one hunk; a diff touching a `.c`, `.rs` and `.py` file with several hunks each; a rename with `similarity index`, `rename from`, `rename to`; a `Binary files a/x.bin and b/x.bin differ` entry; a new file with `new file mode 100644` and `--- /dev/null`; a deletion with `+++ /dev/null`; and a file ending in `\ No newline at end of file`.

- [ ] **Step 2: Write the failing parser tests**

`parse_test.go` asserts for each fixture: the number of files; each file's `OldPath`, `NewPath` and `Kind`; hunk counts; and for `simple_go.diff` the complete `[]Line` of the first hunk with exact `Kind`, `OldLine`, `NewLine` and `Text` values. `Text` excludes the leading `+`, `-` or space. The `\ No newline at end of file` marker must not become a `Line`. Binary files must yield `Binary: true` and no hunks. A malformed hunk header must return an error naming the offending line.

`filter_test.go` asserts `IsVendored` is true for paths containing a `vendor/`, `third_party/`, `node_modules/`, `.git/` or `target/debug/` segment and false for `internal/vendorish/x.go`. `IsGenerated` is true when the first 1 KiB matches `^// Code generated .* DO NOT EDIT\.$` on any line, or contains `@generated`, and false otherwise.

Run: `go test ./internal/vcs/gitdiff/ -v` — expected FAIL.

- [ ] **Step 3: Implement the unified diff parser**

Parse without external dependencies. Handle `diff --git a/X b/Y`, `old mode`/`new mode`, `new file mode`, `deleted file mode`, `similarity index`, `rename from`/`rename to`, `index`, `--- `/`+++ ` (including `/dev/null`), `Binary files ... differ`, and `@@ -a,b +c,d @@ optional section heading`. A missing count in a hunk header means 1. Track old and new line counters across the hunk so every `Line` carries correct numbers. Set `Language` via `model.DetectLanguage(NewPath)`, falling back to `OldPath` for deletions.

- [ ] **Step 4: Implement ingest**

`Ingest` runs `git -C <repoRoot> diff --no-color --no-ext-diff -U3 --find-renames <revRange>` via `exec.CommandContext`, parses stdout, applies the vendored/generated/binary filters (marking rather than removing when `IncludeGenerated`/`IncludeVendored` are set, removing otherwise), truncates to `MaxFiles` when positive, and fills `ChangeSet.Source = "git"`, `RepoRoot`, and `Refs` by resolving the range endpoints with `git rev-parse`. For `A..B`, `BaseSHA` and `StartSHA` are the resolved `A` and `HeadSHA` is the resolved `B`. A non-zero git exit status returns an error including the first 500 bytes of stderr.

`ingest_test.go` creates a real temporary git repository with `git init`, two commits touching a `.go` and a `.py` file, and asserts the resulting `ChangeSet`. It sets `GIT_AUTHOR_*`/`GIT_COMMITTER_*` and `-c commit.gpgsign=false` so it works on any machine, and skips with `t.Skip` if `git` is not on `PATH`.

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/vcs/gitdiff/ -v` — expected PASS.

- [ ] **Step 6: Commit**

```bash
git add -A
git commit -m "feat: parse unified diffs and ingest local git ranges"
```

---

### Task 4: GitLab merge request ingest

**Files:**
- Create: `internal/vcs/gitlab/client.go`, `internal/vcs/gitlab/ingest.go`
- Create: `internal/vcs/gitlab/client_test.go`, `internal/vcs/gitlab/ingest_test.go`
- Create: `test/testdata/gitlab/mr.json`, `test/testdata/gitlab/mr_changes.json`, `test/testdata/gitlab/version.json`

**Interfaces:**
- Consumes: `config.GitLab`, `model` types, `gitdiff.ParseUnified` for per-file hunk parsing.
- Produces: `gitlab.Client` with `New(cfg config.GitLab, token string) (*Client, error)`, `(*Client).FetchMergeRequest(ctx context.Context, project string, iid int) (*model.ChangeSet, error)`, `(*Client).InstanceVersion(ctx context.Context) (string, string, error)`, and `(*Client).Raw() *gogitlab.Client`.

- [ ] **Step 1: Record fixtures**

Write `mr.json` as a single merge request payload containing at least `iid`, `title`, `description`, `source_branch`, `target_branch`, `sha`, and a `diff_refs` object with `base_sha`, `head_sha`, `start_sha`. Write `mr_changes.json` as a merge request changes payload whose `changes` array has entries with `old_path`, `new_path`, `new_file`, `renamed_file`, `deleted_file`, and a `diff` string containing real `@@` hunks for a `.go` file and a `.cpp` file. Write `version.json` as `{"version":"18.2.1-ee","revision":"abc1234"}`.

- [ ] **Step 2: Write the failing tests**

`client_test.go` starts an `httptest.Server` that serves `/api/v4/version` from `version.json` and asserts `InstanceVersion` returns `18.2.1-ee` and `abc1234`, and that a 401 response produces an error that does not contain the token string.

`ingest_test.go` serves `/api/v4/projects/{urlencoded}/merge_requests/7` and the changes endpoint from the fixtures, then asserts the returned `ChangeSet` has `Source == "gitlab"`, `MRIID == 7`, the diff refs from the fixture, two files with correct paths, kinds and languages, and hunk line numbers parsed from the embedded `diff` strings. A change entry whose `diff` is empty and which is flagged binary must yield `Binary: true` with no hunks.

Run: `go test ./internal/vcs/gitlab/ -v` — expected FAIL.

- [ ] **Step 3: Implement the client**

Use `gitlab.com/gitlab-org/api/client-go/v2`. Construct with `gogitlab.NewClient(token, gogitlab.WithBaseURL(cfg.URL), gogitlab.WithHTTPClient(httpClient))` where `httpClient` has `cfg.Timeout` and, when `cfg.InsecureSkipVerify` is set, a transport with `InsecureSkipVerify: true` and a warning logged once. Return an error when `cfg.URL` is empty or the token is empty.

Errors must be wrapped so the token never appears; when the library error contains the token, redact it.

- [ ] **Step 4: Implement MR ingest**

Fetch the merge request, then its changes with `GetMergeRequestChanges`. For each change, run the embedded `diff` string through `gitdiff.ParseUnified` by synthesising the two header lines the parser needs, or by exposing a `ParseHunks(diff string, oldPath, newPath string) ([]model.Hunk, error)` helper in `gitdiff` if that is cleaner — if you add the helper, note it in your report because it changes `gitdiff`'s public surface. Derive `ChangeKind` from `new_file`, `deleted_file`, `renamed_file`, defaulting to modified. Apply the same vendored/generated/binary filtering as Task 3 by calling the `gitdiff` filters.

- [ ] **Step 5: Run the tests and commit**

Run: `go test ./internal/vcs/gitlab/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: ingest GitLab merge requests into the change set model"
```

---

### Task 5: Analyzer interface and parallel runner

**Files:**
- Create: `internal/analyzers/analyzer.go`, `internal/analyzers/runner.go`, `internal/analyzers/exec.go`
- Create: `internal/analyzers/analyzer_test.go`, `internal/analyzers/runner_test.go`, `internal/analyzers/exec_test.go`

**Interfaces:**
- Consumes: `config.Analyzer`, `model` types.
- Produces:

```go
package analyzers

type Request struct {
	RepoRoot  string
	Files     []string
	Languages []model.Language
}

type Result struct {
	Analyzer   string
	Findings   []model.Finding
	Skipped    bool
	SkipReason string
	Duration   time.Duration
	Err        error
}

type Analyzer interface {
	Name() string
	Supports(lang model.Language) bool
	Run(ctx context.Context, req Request) (Result, error)
}

type Runner struct { /* ... */ }

func NewRunner(analyzers []Analyzer, concurrency int, log *slog.Logger) *Runner
func (r *Runner) Run(ctx context.Context, req Request) []Result
func FromConfig(cfgs []config.Analyzer, parse ParserRegistry, log *slog.Logger) ([]Analyzer, error)
type ParserRegistry map[string]OutputParser
type OutputParser func(stdout, stderr []byte, req Request) ([]model.Finding, error)
```

- [ ] **Step 1: Write the failing runner tests**

`runner_test.go` uses fake analyzers implementing the interface in the test file:
- All analyzers run and every result is returned, in a deterministic order sorted by analyzer name.
- An analyzer that returns an error yields a `Result` with `Err` set while the other results are still present; `Run` itself never returns an error.
- An analyzer that blocks past the context deadline is cancelled and its result carries a deadline error; the runner returns within a small multiple of the deadline.
- Concurrency is respected: with `concurrency = 2` and four analyzers that record concurrent entry via an atomic counter, the observed maximum is 2.
- A panicking analyzer is recovered into `Err` and does not crash the runner.

`exec_test.go` covers the command analyzer without needing real tools:
- A configured analyzer whose `Command` does not exist on `PATH` and which is `Optional: true` produces `Skipped: true` with a reason naming the binary, and no error.
- The same with `Optional: false` produces `Err` set.
- Argument templating expands `{{.Files}}` into one argument per file, preserving order, and leaves other args untouched.
- Exit status 1 with parseable stdout is treated as success, because linters exit non-zero when they find issues; a documented `SuccessExitCodes []int` on the command analyzer defaults to `{0, 1}`.
- Stdout larger than a 16 MiB cap returns an error rather than growing without bound.

Run: `go test ./internal/analyzers/ -v` — expected FAIL.

- [ ] **Step 2: Implement the analyzer interface and command analyzer**

`exec.go` defines `commandAnalyzer` built from `config.Analyzer` plus an `OutputParser` looked up in the registry by `Format`. It resolves the binary with `exec.LookPath`, runs `exec.CommandContext` with a per-analyzer timeout derived from `config.Analyzer.Timeout` (default 120s), captures bounded stdout and stderr, and delegates parsing.

`Supports` returns true when `config.Analyzer.Languages` is empty or contains the language string.

- [ ] **Step 3: Implement the runner**

Bounded worker pool using a semaphore channel; `errgroup` is not required. Recover panics per analyzer. Sort results by analyzer name before returning.

- [ ] **Step 4: Run the tests and commit**

Run: `go test ./internal/analyzers/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add analyzer interface, command analyzer and parallel runner"
```

---

### Task 6: SARIF ingest and per-tool output adapters

**Files:**
- Create: `internal/analyzers/sarif/sarif.go`, `internal/analyzers/sarif/convert.go`, `internal/analyzers/sarif/sarif_test.go`
- Create: `internal/analyzers/adapters/registry.go`, `internal/analyzers/adapters/clippy.go`, `internal/analyzers/adapters/govet.go`, `internal/analyzers/adapters/golangcilint.go`, `internal/analyzers/adapters/staticcheck.go`, `internal/analyzers/adapters/ruff.go`, `internal/analyzers/adapters/mypy.go`, `internal/analyzers/adapters/clangtidy.go`, `internal/analyzers/adapters/cppcheck.go`, `internal/analyzers/adapters/diffonly.go`
- Create: one `_test.go` per adapter
- Create: `internal/analyzers/scope.go`, `internal/analyzers/scope_test.go`
- Create: `test/testdata/analyzers/{semgrep.sarif,clippy.jsonl,govet.txt,golangci-lint.json,staticcheck.json,ruff.json,mypy.json,clang-tidy.txt,cppcheck.xml,clang-format.diff,rustfmt.diff}`

**Interfaces:**
- Consumes: `analyzers.OutputParser`, `model.Finding`.
- Produces: `adapters.Registry() analyzers.ParserRegistry` keyed by format name: `sarif`, `clippy-json`, `govet-text`, `golangci-lint-json`, `staticcheck-json`, `ruff-json`, `mypy-json`, `clang-tidy-text`, `cppcheck-xml`, `format-diff`; plus `analyzers.RestrictToChangedLines(findings []model.Finding, cs *model.ChangeSet, mode ScopeMode) []model.Finding` with `ScopeMode` values `ScopeChangedLines`, `ScopeChangedFiles`, `ScopeAll`.

- [ ] **Step 1: Record real tool output fixtures**

Each fixture must be realistic output for the named tool, containing at least two findings in different files and at least one finding with a column and a rule identifier. Because most tools are not installed, write the fixtures from the tools' documented formats:
- `semgrep.sarif` — SARIF 2.1.0 with `runs[0].tool.driver.name`, `rules`, and `results` carrying `ruleId`, `level`, `message.text`, `locations[0].physicalLocation.artifactLocation.uri` and `region.startLine`/`startColumn`/`endLine`.
- `clippy.jsonl` — newline-delimited `cargo` messages: objects with `reason: "compiler-message"` whose `message` has `code.code`, `level`, `message`, and `spans[]` with `file_name`, `line_start`, `line_end`, `column_start`, `is_primary`. Include one `reason: "build-finished"` line that must be ignored.
- `govet.txt` — lines `path/file.go:12:5: message`.
- `golangci-lint.json` — object with `Issues[]` each having `FromLinter`, `Text`, `Pos{Filename,Line,Column}`, `Severity`.
- `staticcheck.json` — newline-delimited objects with `code`, `severity`, `location{file,line,column}`, `message`.
- `ruff.json` — array of objects with `code`, `message`, `filename`, `location{row,column}`, `end_location`, `url`.
- `mypy.json` — newline-delimited objects with `file`, `line`, `column`, `severity`, `message`, `code`.
- `clang-tidy.txt` — lines `path/file.cpp:12:5: warning: message [check-name]` followed by source context lines that must be ignored.
- `cppcheck.xml` — cppcheck version 2 XML with `<errors><error id severity msg verbose><location file line column/></error></errors>`.
- `clang-format.diff` and `rustfmt.diff` — unified diffs representing formatting differences.

- [ ] **Step 2: Write the failing adapter tests**

One test per adapter reads its fixture and asserts the exact resulting `[]model.Finding`: `RuleID`, `Tool`, `Path`, `Line`, `EndLine`, `Severity`, `Title`, `Origin == model.OriginAnalyzer`, and a non-empty `Fingerprint`. Rules for the mapping:
- `RuleID` is `<tool>.<native rule id>`; when a tool gives no rule id, use `<tool>.<slug of message>` truncated to 60 characters.
- Paths are made repository-relative and cleaned; an absolute path under `RepoRoot` is relativised, a path outside `RepoRoot` causes the finding to be dropped with a debug log.
- Severity mapping: SARIF `error`→`major`, `warning`→`minor`, `note`/`none`→`info`; clippy `error`→`major`, `warning`→`minor`; cppcheck `error`→`major`, `warning`→`minor`, `style`/`performance`/`portability`/`information`→`info`; mypy `error`→`major`, `note`→`info`; ruff and golangci-lint default to `minor`; `format-diff` findings are always `info` with rule id `<tool>.format`.
- `Confidence` is `1.0` for analyzer findings.
- A `format-diff` parser emits one finding per changed hunk of the diff, pointing at the hunk's new start line, with the hunk body in `Suggestion`.
- Malformed input returns an error naming the format; a single unparseable line inside a line-oriented format is skipped with a debug log while other lines still parse.

`scope_test.go` asserts `RestrictToChangedLines` keeps only findings whose `Path` is a changed file and whose `Line` is an added line under `ScopeChangedLines`, keeps any line in a changed file under `ScopeChangedFiles`, and keeps everything under `ScopeAll`.

Run: `go test ./internal/analyzers/... -v` — expected FAIL.

- [ ] **Step 3: Implement the SARIF reader**

Define only the SARIF subset needed: `version`, `runs[].tool.driver.{name,rules[].{id,shortDescription.text,defaultConfiguration.level,help.text}}`, `runs[].results[].{ruleId,ruleIndex,level,message.text,locations[].physicalLocation.{artifactLocation.uri,region.{startLine,startColumn,endLine,endColumn,snippet.text}}},partialFingerprints`. Resolve a result's level from the result, then the rule's default configuration, then `warning`. Strip a `file://` prefix from `artifactLocation.uri` and URL-decode it.

- [ ] **Step 4: Implement the adapters and the registry**

Each adapter is a small file with one `OutputParser`. Share the path relativisation, severity mapping and rule-id slugging in `internal/analyzers/adapters/common.go` so the logic exists once.

- [ ] **Step 5: Run the tests and commit**

Run: `go test ./internal/analyzers/... -v` — expected PASS.

```bash
git add -A
git commit -m "feat: normalise analyzer output through SARIF and per-tool adapters"
```

---

### Task 7: Report renderers for Code Quality, SAST, Markdown and SARIF

**Files:**
- Create: `internal/report/report.go`, `internal/report/codeclimate.go`, `internal/report/sast.go`, `internal/report/markdown.go`, `internal/report/sarif.go`
- Create: `internal/report/codeclimate_test.go`, `internal/report/sast_test.go`, `internal/report/markdown_test.go`, `internal/report/sarif_test.go`

**Interfaces:**
- Consumes: `model.Finding`, `model.DiffRefs`.
- Produces:

```go
package report

type Stats struct {
	TotalFindings   int
	BySeverity      map[model.Severity]int
	ByOrigin        map[model.Origin]int
	FilesReviewed   int
	AnalyzersRun    []string
	AnalyzersSkipped []string
	LLMCalls        int
	PromptTokens    int
	CompletionTokens int
	Duration        time.Duration
}

type Report struct {
	Findings    []model.Finding
	Summary     string
	Refs        model.DiffRefs
	ProjectPath string
	MRIID       int
	Stats       Stats
	GeneratedAt time.Time
	ToolVersion string
}

func CodeClimate(r *Report) ([]byte, error)
func SAST(r *Report, schemaVersion string) ([]byte, error)
func Markdown(r *Report) string
func SARIF(r *Report) ([]byte, error)
func (r *Report) MaxSeverity() model.Severity
func (r *Report) ExceedsGate(failOn string) bool
```

- [ ] **Step 1: Write the failing tests**

`codeclimate_test.go`:
- Output unmarshals into `[]map[string]any` and every element has non-empty `description`, `check_name`, `fingerprint`, `severity`, `location.path`, `location.lines.begin`.
- `severity` is always one of the five allowed values.
- `location.path` never begins with `./` or `/`.
- The first byte is `[` — no byte order mark.
- An empty report renders `[]`, not `null`.
- A finding with `Line == 0` is rendered with `begin: 1`, because the field is required and must be a positive integer.

`sast_test.go`:
- Output unmarshals into a struct with `version`, `scan`, `vulnerabilities`.
- `version` equals the passed schema version, and passing an empty string returns an error.
- `scan` contains `analyzer{id,name,version,vendor{name}}`, `scanner{id,name,version,vendor{name}}`, `type == "sast"`, `status == "success"`, and RFC3339 `start_time`/`end_time` without a timezone suffix in the format GitLab uses (`2006-01-02T15:04:05`).
- Every vulnerability has a non-empty `id`, at least one `identifiers` entry with `type`, `name`, `value`, a `location` with `file` and `start_line`, and a `severity` in GitLab's set `Info|Unknown|Low|Medium|High|Critical`. Assert the mapping `info→Info`, `minor→Low`, `major→Medium`, `critical→High`, `blocker→Critical`.
- A finding carrying a CWE produces a second identifier of type `cwe`.
- `id` is stable for the same finding across two renders.

`markdown_test.go`: the rendered document contains the hidden marker `<!-- crev:summary -->` as its first line, a findings table ordered by severity rank descending then path, a per-severity count line, and a footer naming the tool version. A report with zero findings renders an explicit "no findings" line and still carries the marker.

`sarif_test.go`: output has `version: "2.1.0"`, a driver named `crev`, one rule per distinct `RuleID`, and results whose `ruleIndex` points at the right rule.

Run: `go test ./internal/report/ -v` — expected FAIL.

- [ ] **Step 2: Implement the renderers**

Marshal with `json.MarshalIndent(v, "", "  ")` and never write a BOM. For SAST vulnerability ids use a deterministic UUIDv5-style value derived from the fingerprint: take the first 32 hex characters of the fingerprint and format them as `8-4-4-4-12`, since GitLab requires a UUID-shaped string. Document that this is derived, not random, so re-runs are stable.

- [ ] **Step 3: Run the tests and commit**

Run: `go test ./internal/report/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: render Code Quality, SAST, Markdown and SARIF reports"
```

---

### Task 8: tree-sitter parsing and symbol extraction

**Files:**
- Create: `internal/lang/lang.go`, `internal/lang/parser.go`, `internal/lang/queries.go`, `internal/lang/symbols.go`
- Create: `internal/lang/parser_test.go`, `internal/lang/symbols_test.go`
- Create: `test/testdata/fixtures/c/sample.c`, `test/testdata/fixtures/cpp/sample.cpp`, `test/testdata/fixtures/rust/sample.rs`, `test/testdata/fixtures/go/sample.go`, `test/testdata/fixtures/python/sample.py`
- Modify: `go.mod`

**Interfaces:**
- Consumes: `model.Language`.
- Produces:

```go
package lang

type SymbolKind string

const (
	SymbolFunction  SymbolKind = "function"
	SymbolMethod    SymbolKind = "method"
	SymbolType      SymbolKind = "type"
	SymbolField     SymbolKind = "field"
	SymbolVariable  SymbolKind = "variable"
	SymbolMacro     SymbolKind = "macro"
	SymbolNamespace SymbolKind = "namespace"
)

type Symbol struct {
	Name      string
	Kind      SymbolKind
	Path      string
	StartLine int
	EndLine   int
	Receiver  string
	Signature string
}

type Parser struct{ /* holds one tree-sitter parser per language */ }

func NewParser() *Parser
func (p *Parser) Close()
func (p *Parser) Supported(lang model.Language) bool
func (p *Parser) Definitions(lang model.Language, path string, src []byte) ([]Symbol, error)
func (p *Parser) EnclosingDefinition(lang model.Language, path string, src []byte, line int) (Symbol, bool, error)
func (p *Parser) ReferencedIdentifiers(lang model.Language, src []byte, startLine, endLine int) ([]string, error)
```

- [ ] **Step 1: Add the dependencies**

```bash
go get github.com/tree-sitter/go-tree-sitter@latest
go get github.com/tree-sitter/tree-sitter-c@latest
go get github.com/tree-sitter/tree-sitter-cpp@latest
go get github.com/tree-sitter/tree-sitter-rust@latest
go get github.com/tree-sitter/tree-sitter-go@latest
go get github.com/tree-sitter/tree-sitter-python@latest
```

Grammar packages are imported from their `bindings/go` subpackage, for example `tree_sitter_cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"`, and a language is built with `tree_sitter.NewLanguage(tree_sitter_cpp.Language())`. Verify the build with `CGO_ENABLED=1 go build ./...` before writing further code; if a grammar module fails to compile, report it as BLOCKED with the compiler output rather than working around it.

- [ ] **Step 2: Write the fixtures**

Each fixture is a small but realistic file (40-90 lines) exercising the constructs the queries must find:
- `sample.c`: two functions, a struct, a `#define` macro, a static global, a function calling the other.
- `sample.cpp`: a namespace, a class with two methods and a field, a free function template, a call chain.
- `sample.rs`: a struct, an `impl` block with two methods, a free function, a trait with one method, a call to the method.
- `sample.go`: a struct type, a method with a receiver, two functions, a call.
- `sample.py`: a class with two methods, a module-level function, a decorated function, a call.

- [ ] **Step 3: Write the failing tests**

`parser_test.go` asserts `Definitions` returns the expected symbol names, kinds and line ranges for each fixture. Assert exact names and kinds; assert `StartLine`/`EndLine` are 1-based and that `StartLine <= EndLine`. Assert an unsupported language returns an error rather than an empty slice.

`symbols_test.go` asserts `EnclosingDefinition` returns the correct function for a line inside its body in each language, returns `false` for a line at file scope, and that `ReferencedIdentifiers` for the line range of a call site includes the callee name and excludes language keywords.

Add a test asserting `Close` is safe to call twice.

Run: `CGO_ENABLED=1 go test ./internal/lang/ -v` — expected FAIL.

- [ ] **Step 4: Implement the parser with tree-sitter queries**

`queries.go` holds one query string per language as a Go constant with capture names `@name`, `@def`, `@receiver`. Use node types as documented by each grammar: for Go `function_declaration`, `method_declaration`, `type_spec`; for Rust `function_item`, `struct_item`, `impl_item`, `trait_item`; for C `function_definition`, `struct_specifier`, `preproc_def`, `declaration`; for C++ additionally `class_specifier`, `namespace_definition`, `field_declaration`; for Python `function_definition`, `class_definition`, `decorated_definition`.

Because grammar node names can differ from the plan by version, write the queries by first printing the parse tree of the fixtures with `RootNode().ToSexp()` in a scratch test and reading the actual node names. Do not guess.

`Parser` must lazily create and cache one `tree_sitter.Parser` per language and close all of them in `Close`. Every `Tree` and `QueryCursor` must be closed; the Go bindings rely on explicit `Close` because finalizers are unreliable with CGO. Guard the parser cache with a mutex so a `Parser` is safe for concurrent use, and state that guarantee in the doc comment.

`ReferencedIdentifiers` collects identifier-like nodes intersecting the line range, deduplicates, sorts, and filters a per-language keyword set.

- [ ] **Step 5: Run the tests and commit**

Run: `CGO_ENABLED=1 go test ./internal/lang/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: parse C, C++, Rust, Go and Python with tree-sitter for symbol extraction"
```

---

### Task 9: Repository symbol index, blast radius and context budgeting

**Files:**
- Create: `internal/context/context.go`, `internal/context/builtin.go`, `internal/context/index.go`, `internal/context/budget.go`
- Create: `internal/context/index_test.go`, `internal/context/builtin_test.go`, `internal/context/budget_test.go`

**Interfaces:**
- Consumes: `lang.Parser`, `model.ChangeSet`, `config.Context`.
- Produces:

```go
package context

type Kind string

const (
	KindDefinitions Kind = "definitions"
	KindCallers     Kind = "callers"
	KindImpact      Kind = "impact"
	KindTests       Kind = "tests"
	KindAPIContract Kind = "api_contract"
)

type Freshness string

const (
	FreshnessFresh   Freshness = "fresh"
	FreshnessStale   Freshness = "stale"
	FreshnessPartial Freshness = "partial"
	FreshnessUnknown Freshness = "unknown"
)

type Request struct {
	RepoRoot     string
	Path         string
	Symbol       string
	StartLine    int
	EndLine      int
	Kind         Kind
	BudgetTokens int
}

type Item struct {
	Provider  string
	Kind      Kind
	Path      string
	StartLine int
	EndLine   int
	Symbol    string
	Content   string
}

type Pack struct {
	Items           []Item
	Freshness       Freshness
	Providers       []string
	TokensEstimated int
	Notes           []string
}

type Provider interface {
	Name() string
	Fetch(ctx gocontext.Context, req Request) (Pack, error)
	Close() error
}

type Index struct{ /* ... */ }

func BuildIndex(ctx gocontext.Context, repoRoot string, p *lang.Parser, opts IndexOptions) (*Index, error)
type IndexOptions struct { MaxFiles int; MaxFileBytes int64; Languages []model.Language }
func (i *Index) DefinitionsOf(symbol string) []lang.Symbol
func (i *Index) ReferencesTo(symbol string) []Reference
type Reference struct { Path string; Line int; Text string }
func (i *Index) BlastRadius(symbols []string, maxDepth int) []Reference

func NewBuiltin(p *lang.Parser, idx *Index) Provider
func EstimateTokens(s string) int
func PackItems(items []Item, budgetTokens int) ([]Item, int)
func Multi(providers ...Provider) Provider
```

- [ ] **Step 1: Write the failing index tests**

`index_test.go` builds a temporary repository on disk with four small files across Go, Rust, C and Python where one symbol is defined in one file and referenced from two others, then asserts:
- `DefinitionsOf` finds the definition with the right path and line.
- `ReferencesTo` finds both references and does not report the definition site itself.
- References inside comments and string literals are not reported.
- `BlastRadius` with `maxDepth: 1` returns the direct references and with `maxDepth: 2` additionally returns references to the enclosing functions of those references.
- Files above `MaxFileBytes` are skipped and named in a returned diagnostic rather than causing an error.
- A file with a syntax error is skipped without failing the build.

`budget_test.go` asserts `EstimateTokens` is monotonic in input length and returns roughly `len/4` for ASCII, `PackItems` keeps items in order until the budget is exhausted, always keeps at least one item even when it alone exceeds the budget (truncating its `Content` at a line boundary and appending a `... truncated` marker), and reports the total estimate it kept.

`builtin_test.go` asserts the builtin provider returns the enclosing definition for `KindDefinitions`, reference sites for `KindCallers`, `Freshness == FreshnessFresh`, and an empty pack with `FreshnessPartial` when the index is nil.

Run: `CGO_ENABLED=1 go test ./internal/context/ -v` — expected FAIL.

- [ ] **Step 2: Implement the index**

Walk the repository with `filepath.WalkDir`, skipping directories excluded by `gitdiff.IsVendored` plus `.git`, and skipping generated files. Parse each supported file once with `lang.Parser`, storing definitions in a `map[string][]lang.Symbol`. For references, scan token positions from the parse tree rather than plain text search so comments and strings are excluded. Build the index concurrently with a worker pool bounded by `runtime.NumCPU()`.

`EstimateTokens` uses `len(s)/4 + 1`, documented as a deliberate cheap approximation, because the model's tokenizer is not available in-process.

- [ ] **Step 3: Implement the builtin provider and Multi**

`Multi` fans out to providers in order, concatenates items, and reduces freshness to the worst label present, where the ordering is `fresh > partial > stale > unknown`. A provider error is recorded in `Notes` and does not fail the whole fetch as long as one provider succeeded; if all fail, return the error.

- [ ] **Step 4: Run the tests and commit**

Run: `CGO_ENABLED=1 go test ./internal/context/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: index repository symbols, compute blast radius and budget context packs"
```

---

### Task 10: MCP context provider with a CodeCortex profile

**Files:**
- Create: `internal/context/mcp.go`, `internal/context/mcp_test.go`
- Create: `internal/context/mcpfake/server.go`
- Modify: `go.mod`

**Interfaces:**
- Consumes: `context.Provider`, `config.ContextProvider`.
- Produces: `context.NewMCP(cfg config.ContextProvider, log *slog.Logger) (Provider, error)` and `context.MCPToolMapping` documenting which MCP tool serves which `Kind`.

- [ ] **Step 1: Add the dependency**

```bash
go get github.com/modelcontextprotocol/go-sdk@latest
```

The client connects over stdio with `mcp.NewClient(&mcp.Implementation{Name: "crev", Version: version.Version}, nil)` and `&mcp.CommandTransport{Command: exec.Command(cfg.Command, cfg.Args...)}`, then calls tools with `session.CallTool(ctx, &mcp.CallToolParams{Name: ..., Arguments: map[string]any{...}})`.

- [ ] **Step 2: Write the failing tests using a fake MCP server**

`internal/context/mcpfake/server.go` is a tiny MCP server binary-agnostic helper: it builds an `mcp.Server` exposing three tools named `get_patch_context`, `get_api_contract` and `get_impact_graph` that return canned JSON text content, and serves it over `mcp.StdioTransport` when run as a subprocess. Expose `mcpfake.Main()` so a test can build a helper binary with `go test -run TestHelperProcess` style dispatch, or, simpler and preferred, have `mcpfake` provide an `InProcessTransport` factory so the test needs no subprocess. Choose the in-process route and say so in your report.

`mcp_test.go` asserts:
- `Fetch` with `KindDefinitions` calls `get_patch_context` and converts its text content into `Item` values with the path and line range from the payload.
- A tool name absent from `cfg.Tools` is never called, and requesting a `Kind` whose tool is not allow-listed returns an empty pack with a note rather than an error.
- A tool returning `IsError: true` yields `FreshnessUnknown` and a note naming the tool, not a hard failure.
- A payload whose `freshness` field is `stale` propagates `FreshnessStale`.
- A context deadline shorter than the fake server's delay returns a deadline error and `Close` still shuts the session down.
- `Close` is idempotent.

Run: `go test ./internal/context/ -run MCP -v` — expected FAIL.

- [ ] **Step 3: Implement the provider**

Map `Kind` to tool names, defaulting to CodeCortex names: `KindDefinitions`/`KindImpact`→`get_patch_context` and `get_impact_graph`, `KindAPIContract`→`get_api_contract`, `KindTests`→`get_test_context`, `KindCallers`→`get_impact_graph`. Only call a tool present in `cfg.Tools`. Always pass a bounded `budget_tokens` argument taken from `Request.BudgetTokens` and an `include_paths` argument containing `Request.Path`, because the CodeCortex contract expects scoped calls.

Parse tool text content as JSON leniently: accept either an object with an `items` array or a flat array; accept keys `path`, `start_line`/`startLine`, `end_line`/`endLine`, `symbol`, `content`/`snippet`, and a top-level `freshness`. Unknown shapes produce one `Item` carrying the raw text with a note, so a differently shaped server still contributes something instead of erroring.

Connect lazily on first `Fetch` and reuse the session. A connection failure when `cfg.Enabled` is true returns an error from `Fetch` once and then degrades to empty packs with a note, so a missing `cortex` binary never breaks a review.

- [ ] **Step 4: Run the tests and commit**

Run: `go test ./internal/context/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add MCP context provider with CodeCortex tool mapping"
```

---

### Task 11: LLM client with structured output

**Files:**
- Create: `internal/llm/client.go`, `internal/llm/openai.go`, `internal/llm/schema.go`, `internal/llm/json.go`, `internal/llm/fake.go`
- Create: `internal/llm/openai_test.go`, `internal/llm/json_test.go`, `internal/llm/schema_test.go`

**Interfaces:**
- Consumes: `config.LLM`.
- Produces:

```go
package llm

type Schema struct {
	Name string
	JSON json.RawMessage
}

type Request struct {
	Role   string
	System string
	User   string
	Schema *Schema
}

type Usage struct {
	PromptTokens     int
	CompletionTokens int
}

type Response struct {
	Text     string
	Model    string
	Usage    Usage
	Attempts int
}

type Client interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Usage() Usage
}

func NewOpenAI(cfg config.LLM, apiKey string, log *slog.Logger) (Client, error)
func ExtractJSON(text string) (json.RawMessage, error)
func Decode[T any](text string) (T, error)
func NewFake(responses map[string]string) *Fake
```

- [ ] **Step 1: Write the failing tests**

`json_test.go` asserts `ExtractJSON` handles: bare JSON; JSON wrapped in a ```json fenced block; JSON preceded by prose; JSON followed by prose; a leading `<think>...</think>` block that must be stripped; and returns an error for text with no JSON. It must find the outermost balanced `{...}` or `[...]`, respecting braces inside string literals and escaped quotes. Include a case with `{"s":"a}b"}` proving string-aware scanning.

`schema_test.go` asserts the request body carries `response_format.type == "json_schema"` with `json_schema.name` and `json_schema.schema` when the mode is `json_schema`; carries `extra_body`-equivalent top-level `structured_outputs.json` when the mode is `vllm_structured_outputs`; and carries neither when the mode is `none`. It also asserts the generated schema sets `additionalProperties: false` at every object level, because vLLM's backends reject or mis-handle open objects.

`openai_test.go` uses `httptest`:
- A successful chat completion returns the message content, model name and usage.
- The `Authorization: Bearer` header is present only when an API key is configured.
- Role configuration selects the model, temperature, max tokens and seed for the named role, and an unknown role returns an error naming it.
- A 429 and a 500 are retried up to `MaxRetries` with the attempt count reported; a 400 is not retried.
- A response whose content violates the schema is retried once with an appended corrective instruction, and the second attempt's result is returned.
- The request honours the context deadline.
- `Usage` accumulates across calls.
- The error for a failed request never contains the API key.

Run: `go test ./internal/llm/ -v` — expected FAIL.

- [ ] **Step 2: Implement the client**

Speak the OpenAI chat completions API directly with `net/http` and `encoding/json`; do not add an SDK dependency. Endpoint is `cfg.BaseURL + "/chat/completions"`. Body fields: `model`, `messages`, `temperature`, `max_tokens`, `seed` when set, `stream: false`, plus the structured-output field selected by the mode. For `vllm_structured_outputs`, emit `"structured_outputs": {"json": <schema>}` as a top-level field, which is what vLLM's OpenAI-compatible server accepts in place of the removed `guided_json`.

Retry with exponential backoff starting at 500 ms and jitter, only for 408, 429 and 5xx, and for transport errors.

`Fake` returns canned text chosen by role, records the requests it received for assertions, and implements the same interface so downstream tasks never touch the network.

- [ ] **Step 3: Run the tests and commit**

Run: `go test ./internal/llm/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add OpenAI-compatible LLM client with schema-constrained output"
```

---

### Task 12: Rule packs and prompt assembly

**Files:**
- Create: `internal/rules/rules.go`, `internal/rules/load.go`, `internal/rules/prompt.go`
- Create: `internal/rules/packs/correctness.yaml`, `concurrency.yaml`, `memory.yaml`, `error_handling.yaml`, `security.yaml`, `api_contract.yaml`, `resource.yaml`, `performance.yaml`
- Create: `internal/rules/load_test.go`, `internal/rules/prompt_test.go`
- Create: `internal/rules/packs/embed.go`

**Interfaces:**
- Consumes: `model.Language`, `model.Severity`, `context.Pack`.
- Produces:

```go
package rules

type Pack struct {
	Category      string            `yaml:"category"`
	Title         string            `yaml:"title"`
	Languages     []string          `yaml:"languages"`
	SeverityFloor model.Severity    `yaml:"severity_floor"`
	SeverityCap   model.Severity    `yaml:"severity_cap"`
	Focus         []string          `yaml:"focus"`
	Exclusions    []string          `yaml:"exclusions"`
	EvidenceRules []string          `yaml:"evidence_rules"`
	Checks        []Check           `yaml:"checks"`
	LanguageNotes map[string]string `yaml:"language_notes"`
}

type Check struct {
	ID          string         `yaml:"id"`
	Description string         `yaml:"description"`
	Severity    model.Severity `yaml:"severity"`
	Languages   []string       `yaml:"languages"`
}

func Load() ([]Pack, error)
func LoadFrom(fsys fs.FS) ([]Pack, error)
func Select(packs []Pack, category string, lang model.Language) (Pack, bool)

type PromptInput struct {
	Pack        Pack
	Language    model.Language
	Path        string
	Hunk        string
	Enclosing   string
	ContextPack context.Pack
	KnownFindings []model.Finding
	MRTitle     string
}

func BuildReviewPrompt(in PromptInput) (system string, user string)
func BuildCriticPrompt(f model.Finding, in PromptInput) (system string, user string)
func BuildTriagePrompt(path string, lang model.Language, hunk string, categories []string) (system string, user string)
func BuildSummaryPrompt(findings []model.Finding, stats string) (system string, user string)
```

- [ ] **Step 1: Write the rule packs**

Each YAML pack has a real, specific `focus` list — the checks a reviewer of that category performs in C, C++, Rust, Go and Python — and an `exclusions` list naming what the category must not report because another pack or a linter owns it. Concretely:
- `concurrency.yaml`: data races on shared mutable state, lock ordering and lock scope, condition-variable predicates, atomics ordering misuse, goroutine and thread lifetime, blocking a lock across I/O, `Send`/`Sync` assumptions in Rust, GIL assumptions in Python. Excludes style and naming.
- `memory.yaml`: lifetime and ownership, use-after-free and double free, buffer bounds, integer overflow feeding an allocation size, alignment, uninitialised reads, `unsafe` blocks in Rust, slice aliasing in Go. Excludes formatting.
- `error_handling.yaml`: ignored return codes, swallowed errors, error paths that leak, partially applied state changes on failure, `errno` handling, `panic`/`unwrap` in library code, exception safety in C++. Excludes missing documentation.
- `security.yaml`: unvalidated input reaching a sink, path traversal, command and SQL injection, secrets in code or logs, weak crypto and misuse of random, TLS verification disabled, deserialisation of untrusted data. Requires a named source and sink in the evidence.
- `api_contract.yaml`: signature or behaviour changes visible to callers, invariant changes, nil and zero-value contracts, error-type changes, backwards compatibility of serialised formats. Requires at least one caller site in the evidence.
- `resource.yaml`: file descriptors, sockets, timers, goroutines and threads not released on every path; missing `defer`/RAII/`with`; unbounded queues and caches.
- `performance.yaml`: work inside a lock, allocation in a hot loop, quadratic behaviour on input size, redundant syscalls, copying large values. Requires the evidence to name why the path is hot.
- `correctness.yaml`: off-by-one, inverted conditions, wrong operator, unreachable or dead branches, incorrect boundary handling, mismatched units, wrong sign, comparison of incompatible values.

Each pack sets `severity_floor: info` and a `severity_cap` appropriate to the category (`security` and `memory` cap at `blocker`; `performance` and `correctness` cap at `major`; others at `critical`).

`evidence_rules` is a list of instructions that will be rendered into the prompt, at minimum: every finding must cite at least one span from the changed file; the cited snippet must be copied verbatim from the provided code; a finding that cannot cite a span must not be reported.

`packs/embed.go` exposes `//go:embed *.yaml` as `var FS embed.FS`.

- [ ] **Step 2: Write the failing tests**

`load_test.go` asserts `Load` returns all eight packs, each with a non-empty `category`, `focus`, `evidence_rules` and a valid severity floor and cap where floor rank is less than or equal to cap rank; that categories are unique; that every `Check.Severity` is valid and within the pack's floor and cap; and that a malformed embedded pack would produce an error (tested with `LoadFrom` over a `fstest.MapFS`).

`prompt_test.go` asserts the built prompts: the system prompt names the category and forbids reporting anything without evidence; the user prompt contains the file path, the hunk text, the enclosing definition, each context item with its path and line range, and the already-known analyzer findings for the region so the model does not restate them; the prompt states the exact JSON shape expected; the critic prompt contains the finding under scrutiny and instructs the model to attempt refutation; and no prompt exceeds a documented character budget for a given input (assert against a concrete number so a regression is visible).

Run: `go test ./internal/rules/ -v` — expected FAIL.

- [ ] **Step 3: Implement loading and prompt assembly**

Use `text/template` with a template per prompt kind, kept in `prompt.go` as constants. Prompts must be deterministic: iterate maps in sorted key order.

- [ ] **Step 4: Run the tests and commit**

Run: `go test ./internal/rules/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add embedded rule packs and deterministic prompt assembly"
```

---

### Task 13: Triage stage

**Files:**
- Create: `internal/pipeline/pipeline.go`, `internal/pipeline/triage.go`, `internal/pipeline/signals.go`
- Create: `internal/pipeline/triage_test.go`, `internal/pipeline/signals_test.go`

**Interfaces:**
- Consumes: `model.ChangeSet`, `lang.Parser`, `llm.Client`, `rules.Pack`, `config.Review`.
- Produces:

```go
package pipeline

type HunkRef struct {
	FileIndex int
	HunkIndex int
	Path      string
	Language  model.Language
}

type State struct {
	Change   *model.ChangeSet
	Analyzer []model.Finding
	LLM      []model.Finding
	Final    []model.Finding
	Triage   map[HunkRef][]string
	Summary  string
	Stats    report.Stats
	Notes    []string
}

type Stage interface {
	Name() string
	Run(ctx context.Context, st *State) error
}

type Triage struct{ /* ... */ }

func NewTriage(p *lang.Parser, client llm.Client, cfg config.Review, log *slog.Logger) *Triage
func SyntacticSignals(lang model.Language, hunkText string) []string
```

- [ ] **Step 1: Write the failing tests**

`signals_test.go` asserts `SyntacticSignals` detects, per language, the signals that map deterministically to categories, and returns them sorted and deduplicated:
- Go: `go ` statement, `sync.` usage, `chan `, `defer `, `recover(`, `unsafe.`, `os.Open`/`os.Create`, `exec.Command`, `database/sql` query calls.
- Rust: `unsafe`, `unwrap()`, `expect(`, `Arc<`, `Mutex<`, `RwLock<`, `spawn(`, `transmute`, `as *`.
- C and C++: `malloc`/`calloc`/`realloc`/`free`, `memcpy`/`strcpy`/`sprintf`, `pthread_`, `std::thread`, `new `/`delete `, `lock(`, `open(`/`fopen(`, `system(`.
- Python: `eval(`, `exec(`, `subprocess`, `pickle`, `threading`, `open(`, `os.system`, `yaml.load`.
Signals must be detected on added lines only, and must not fire inside a line that is entirely a comment for that language.

`triage_test.go` asserts:
- A hunk whose signals map to categories gets exactly those categories without any LLM call, verified by a fake client that fails the test if called.
- A hunk with no signals and more than a configured minimum of changed lines triggers one LLM call whose response selects categories, and unknown categories in the response are discarded.
- `correctness` is always included for every reviewed hunk, because it is the category no signal can rule out.
- Categories not present in `config.Review.Passes` are filtered out.
- A hunk longer than `config.Review.MaxHunkLines` is split into several `HunkRef` entries or truncated — choose truncation, record a note, and assert the note.
- Files beyond `config.Review.MaxFilesReviewed` are skipped with a note.
- An LLM error degrades to the signal-derived categories plus `correctness` and records a note, rather than failing the stage.

Run: `go test ./internal/pipeline/ -v` — expected FAIL.

- [ ] **Step 2: Implement the signal table and triage**

Keep the signal-to-category table as a package-level data structure, one entry per (language, pattern, category), so adding a signal is a data change. Match on added-line text with `strings.Contains` after stripping a trailing line comment; document that this is intentionally cheap and that tree-sitter is used for structure, not for signal matching.

- [ ] **Step 3: Run the tests and commit**

Run: `go test ./internal/pipeline/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add signal-driven triage stage with model assistance for ambiguous hunks"
```

---

### Task 14: Review pass executor

**Files:**
- Create: `internal/pipeline/review.go`, `internal/pipeline/schema.go`
- Create: `internal/pipeline/review_test.go`, `internal/pipeline/schema_test.go`

**Interfaces:**
- Consumes: `State`, `rules`, `context.Provider`, `llm.Client`, `lang.Parser`.
- Produces:

```go
package pipeline

type Review struct{ /* ... */ }

func NewReview(packs []rules.Pack, provider context.Provider, client llm.Client, p *lang.Parser, cfg config.Config, log *slog.Logger) *Review

// FindingSchema is the JSON schema the model must satisfy.
func FindingSchema() *llm.Schema

type modelFinding struct {
	Category    string  `json:"category"`
	CheckID     string  `json:"check_id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Severity    string  `json:"severity"`
	Confidence  float64 `json:"confidence"`
	Path        string  `json:"path"`
	StartLine   int     `json:"start_line"`
	EndLine     int     `json:"end_line"`
	Evidence    []struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Snippet   string `json:"snippet"`
	} `json:"evidence"`
	Suggestion string `json:"suggestion"`
	CWE        string `json:"cwe"`
}
```

- [ ] **Step 1: Write the failing tests**

`schema_test.go` asserts `FindingSchema` produces a schema that: is valid JSON; has a top-level object with a required `findings` array; requires `category`, `title`, `description`, `severity`, `confidence`, `path`, `start_line`, `evidence` on each finding; constrains `severity` with an `enum` of the five values; constrains `confidence` with `minimum: 0` and `maximum: 1`; sets `additionalProperties: false` on every object; and caps `findings` with `maxItems`.

`review_test.go` uses `llm.NewFake` and a stub context provider:
- One LLM call is made per (hunk, category) pair from triage, and the call's user prompt contains that file's hunk text.
- A model response listing two findings yields two `model.Finding` values with `Origin == OriginLLM`, `Tool` naming the review role's model, a fingerprint computed from the primary line's code, and severity clamped into the pack's floor and cap.
- A finding whose `category` differs from the pass's category is discarded with a note.
- A response that is not valid JSON is retried once and then discarded with a note, without failing the stage.
- A response with `confidence` above 1 or below 0 is clamped.
- Concurrency is bounded by a configured value and the aggregated findings are sorted deterministically by path, line, category and rule id, so two runs over the same input produce the same order.
- Context is fetched once per hunk, not once per category, verified by counting stub provider calls.
- A context pack whose freshness is stale or unknown caps the resulting confidence at 0.7 and adds a note.

Run: `go test ./internal/pipeline/ -run Review -v` — expected FAIL.

- [ ] **Step 2: Implement the executor**

For each hunk, fetch context once for `KindDefinitions` and, when the triage categories include `api_contract`, additionally `KindCallers` and `KindAPIContract`. Render the hunk as the diff text of that hunk with line numbers prefixed as `NNNN| ` for the new side so the model can cite real line numbers; document that prefix in the prompt.

Map `modelFinding` to `model.Finding`: `RuleID = "crev." + category + "." + slug(check_id or title)`, `Line = StartLine`, and `Fingerprint = model.ComputeFingerprint(RuleID, Path, codeAtPrimaryLine)`.

- [ ] **Step 3: Run the tests and commit**

Run: `go test ./internal/pipeline/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: execute per-category review passes with schema-constrained findings"
```

---

### Task 15: Verification stage

**Files:**
- Create: `internal/pipeline/verify.go`, `internal/pipeline/grounding.go`, `internal/pipeline/critic.go`, `internal/pipeline/dedup.go`
- Create: `internal/pipeline/grounding_test.go`, `internal/pipeline/critic_test.go`, `internal/pipeline/dedup_test.go`, `internal/pipeline/verify_test.go`

**Interfaces:**
- Consumes: `State`, `llm.Client`, `rules`, `config.Review`, `model.ChangeSet`.
- Produces:

```go
package pipeline

type GroundingResult struct {
	Grounded bool
	Reasons  []string
}

func CheckGrounding(f model.Finding, files FileReader, cs *model.ChangeSet) GroundingResult

type FileReader interface {
	ReadFile(path string) ([]byte, error)
}

type OSFileReader struct{ Root string }

type CriticVerdict string

const (
	VerdictUpheld    CriticVerdict = "upheld"
	VerdictRefuted   CriticVerdict = "refuted"
	VerdictUncertain CriticVerdict = "uncertain"
)

type Verify struct{ /* ... */ }

func NewVerify(client llm.Client, packs []rules.Pack, files FileReader, cfg config.Review, log *slog.Logger) *Verify
func DedupAgainstAnalyzers(llmFindings, analyzerFindings []model.Finding) ([]model.Finding, []string)
func CalibrateSeverity(f model.Finding, pack rules.Pack, corroborated bool) model.Severity
```

- [ ] **Step 1: Write the failing grounding tests**

`grounding_test.go` uses an in-memory `FileReader` and asserts a finding is rejected when:
- It has no evidence spans at all.
- A cited path does not exist.
- A cited line range is out of bounds for the file.
- `StartLine > EndLine`, or `StartLine < 1`.
- The cited snippet does not match the file content at those lines after normalising whitespace and after stripping a leading `NNNN| ` line-number prefix that the model may echo back.
- The cited path escapes the repository root (`../`, absolute path, or a symlink target outside the root).

It is accepted when the snippet matches exactly, matches modulo whitespace, matches a subset of the cited range (the model cited a wider range than the snippet), or when the snippet matches after trailing-comment removal. Each acceptance and rejection reason is asserted by string so the reasons are stable and reviewable.

Also assert that a finding whose primary `Line` is not an added line in the diff is marked with a reason `out-of-diff` but is **not** rejected, because Stage 6 demotes it to the summary instead of dropping it.

- [ ] **Step 2: Write the failing critic tests**

`critic_test.go` with `llm.NewFake`:
- A fake returning `{"verdict":"refuted","reason":"..."}` drops the finding and records the reason in `VerifyNotes`.
- `upheld` keeps the finding and raises confidence by a documented amount, capped at 0.95, because a critic pass is corroboration and not proof.
- `uncertain` keeps the finding but multiplies confidence by a documented factor.
- A malformed critic response is treated as `uncertain` with a note, not as a failure.
- With `config.Review.CriticEnabled == false` no critic call is made.
- The critic prompt includes the evidence snippets and forbids introducing new findings; assert the prompt text.
- Exactly one critic call per surviving finding, verified by call count.

- [ ] **Step 3: Write the failing dedup and calibration tests**

`dedup_test.go`:
- An LLM finding with the same fingerprint as an analyzer finding is dropped.
- An LLM finding within two lines of an analyzer finding in the same file whose categories map to the same concern is dropped, and the mapping table is asserted.
- An LLM finding in the same file but 50 lines away is kept.
- Two LLM findings with the same fingerprint collapse to one, keeping the higher confidence and merging the evidence.
- The returned notes name every dropped fingerprint.

`verify_test.go` asserts the full ordering: grounding runs before the critic so a hallucinated finding never costs an LLM call, verified by asserting the fake client received zero requests when all findings are ungrounded; dedup runs after the critic; gating drops findings below `MinConfidence`; and calibration clamps into the pack's floor and cap and raises severity by one rank when an analyzer corroborates the same region.

Run: `go test ./internal/pipeline/ -run 'Ground|Critic|Dedup|Verify' -v` — expected FAIL.

- [ ] **Step 4: Implement verification**

`OSFileReader` resolves paths with `filepath.Join(Root, path)` then verifies with `filepath.Rel` that the cleaned result stays under `Root`, and rejects symlinks that leave the root by comparing `filepath.EvalSymlinks` output. Cache file contents per run so repeated grounding checks read a file once.

- [ ] **Step 5: Run the tests and commit**

Run: `go test ./internal/pipeline/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: verify findings by grounding, adversarial critique and deduplication"
```

---

### Task 16: Aggregation, ranking and summary

**Files:**
- Create: `internal/pipeline/aggregate.go`, `internal/pipeline/aggregate_test.go`

**Interfaces:**
- Consumes: `State`, `context.Index` for blast radius, `llm.Client` for the summary, `config.Review`.
- Produces: `pipeline.NewAggregate(client llm.Client, idx *context.Index, cfg config.Review, log *slog.Logger) *Aggregate` and `pipeline.Rank(findings []model.Finding, blast map[string]int) []model.Finding`.

- [ ] **Step 1: Write the failing tests**

- `Rank` orders primarily by severity rank descending, then by confidence descending, then by blast radius count descending, then by path and line ascending for determinism. Assert with a table where each tie-breaker is exercised in isolation.
- Analyzer findings and LLM findings are ranked in the same list.
- `MaxFindingsPerFile` keeps the top-ranked findings per file and records the number dropped per file in a note.
- `MaxFindingsTotal` truncates after the per-file cap.
- Findings marked `out-of-diff` are excluded from the inline set but retained in the report with a flag, so Task 19 can place them in the summary. Assert the flag is carried on the finding (add a bool field `InlineEligible` to `model.Finding` in this task and note the model change in your report).
- The summary is produced by one LLM call whose prompt lists the retained findings and the run statistics; a fake client's canned summary appears in `State.Summary`.
- An LLM error yields a deterministic locally-rendered summary instead, and a note; assert the fallback text contains the counts.
- `State.Stats` is filled with per-severity and per-origin counts that match the retained findings.

Run: `go test ./internal/pipeline/ -run Aggregate -v` — expected FAIL.

- [ ] **Step 2: Implement aggregation and run the tests**

Run: `go test ./internal/pipeline/ -v` — expected PASS.

- [ ] **Step 3: Commit**

```bash
git add -A
git commit -m "feat: rank, cap and summarise findings"
```

---

### Task 17: Architectural pass over the blast radius

**Files:**
- Create: `internal/pipeline/architecture.go`, `internal/pipeline/architecture_test.go`
- Create: `internal/rules/packs/architecture.yaml`

**Interfaces:**
- Consumes: `State`, `context.Index`, `context.Provider`, `llm.Client`, `lang.Parser`.
- Produces: `pipeline.NewArchitecture(idx *context.Index, provider context.Provider, client llm.Client, p *lang.Parser, cfg config.Config, log *slog.Logger) *Architecture`.

- [ ] **Step 1: Write the rule pack**

`architecture.yaml` has category `architecture` and focuses on: a changed exported signature or behaviour whose call sites were not updated; a changed error or nil contract; a new dependency edge that crosses a layer boundary declared in configuration; an invariant asserted in one place and violated in another; a serialised-format change without a version bump. `evidence_rules` requires at least one span in a **caller** file, not only in the changed file, because a claim about impact must point at the impacted code.

Add optional `layers` configuration to `config.Review` as `Layers []Layer` with `Layer{Name string; Paths []string; MayDependOn []string}`, defaulting to empty, and document that an empty list disables layering checks.

- [ ] **Step 2: Write the failing tests**

- Only symbols whose definitions changed in the diff are considered, and a diff with no definition changes runs no LLM call.
- For each changed exported symbol, the pass gathers callers from the index (and from the MCP provider when enabled) and builds one prompt per symbol containing the old and new signature lines and up to a configured number of caller sites.
- A finding produced by the pass has category `architecture`, `InlineEligible` false when its primary span is in a caller file outside the diff, and evidence containing at least one caller span; a finding without a caller span is discarded with a note.
- Layer violation detection is deterministic and needs no model: a changed file in layer A importing a package in layer B that A may not depend on produces a finding with rule id `crev.architecture.layer-violation`, severity `major`, confidence `1.0`, and origin `analyzer`. Assert with a fixture config and a Go import in the diff.
- Unexported and test-only symbols are skipped.

Run: `go test ./internal/pipeline/ -run Architecture -v` — expected FAIL.

- [ ] **Step 3: Implement, run and commit**

Run: `CGO_ENABLED=1 go test ./internal/pipeline/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add architectural pass over changed symbols and their blast radius"
```

---

### Task 18: SQLite state store

**Files:**
- Create: `internal/store/store.go`, `internal/store/schema.go`, `internal/store/store_test.go`
- Modify: `go.mod`

**Interfaces:**
- Consumes: `model.Finding`, `report.Report`.
- Produces:

```go
package store

type Store struct{ /* ... */ }

func Open(path string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Migrate(ctx context.Context) error

type Run struct {
	ID          int64
	ProjectPath string
	MRIID       int
	HeadSHA     string
	StartedAt   time.Time
	FinishedAt  time.Time
	ToolVersion string
	Findings    int
}

func (s *Store) StartRun(ctx context.Context, r Run) (int64, error)
func (s *Store) FinishRun(ctx context.Context, id int64, findings int) error

type PublishedFinding struct {
	Fingerprint  string
	ProjectPath  string
	MRIID        int
	DiscussionID string
	NoteID       int
	Path         string
	Line         int
	Severity     model.Severity
	PublishedAt  time.Time
	HeadSHA      string
}

func (s *Store) RecordPublished(ctx context.Context, f PublishedFinding) error
func (s *Store) AlreadyPublished(ctx context.Context, projectPath string, mrIID int, fingerprint string) (PublishedFinding, bool, error)
func (s *Store) PublishedFor(ctx context.Context, projectPath string, mrIID int) ([]PublishedFinding, error)
func (s *Store) SummaryNoteID(ctx context.Context, projectPath string, mrIID int) (int, bool, error)
func (s *Store) SetSummaryNoteID(ctx context.Context, projectPath string, mrIID int, noteID int) error
```

- [ ] **Step 1: Add the dependency**

```bash
go get modernc.org/sqlite@latest
```

Use `modernc.org/sqlite` because it is pure Go and avoids a second C dependency alongside tree-sitter; register it as driver name `sqlite`.

- [ ] **Step 2: Write the failing tests**

Using `t.TempDir()`:
- `Open` creates parent directories and the file; `Migrate` is idempotent across two calls and across two `Open` cycles.
- `RecordPublished` then `AlreadyPublished` round-trips every field including the timestamp truncated to seconds.
- `AlreadyPublished` for an unknown fingerprint returns `found == false` with a nil error.
- The same fingerprint recorded twice for the same MR updates the row rather than duplicating it, and the newest `HeadSHA` wins.
- The same fingerprint for a different MR is a separate row.
- `SummaryNoteID` returns `false` before it is set and the value afterwards.
- `StartRun`/`FinishRun` persist and `FinishedAt` is set.
- Concurrent writers from ten goroutines all succeed, proving the connection is configured for serialised access (`_pragma=busy_timeout(5000)` and `_pragma=journal_mode(WAL)` in the DSN).
- Opening a path that cannot be created returns an error naming the path.

Run: `go test ./internal/store/ -v` — expected FAIL.

- [ ] **Step 3: Implement, run and commit**

Schema in `schema.go` as a slice of migration statements applied in order inside a transaction, with a `schema_version` table. Every query uses parameter binding.

Run: `go test ./internal/store/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: persist published findings and runs in a SQLite store"
```

---

### Task 19: GitLab publisher

**Files:**
- Create: `internal/publish/publish.go`, `internal/publish/gitlab.go`, `internal/publish/artifacts.go`, `internal/publish/body.go`
- Create: `internal/publish/gitlab_test.go`, `internal/publish/artifacts_test.go`, `internal/publish/body_test.go`

**Interfaces:**
- Consumes: `report.Report`, `vcs/gitlab.Client`, `store.Store`, `config.Publish`.
- Produces:

```go
package publish

type Outcome struct {
	InlineCreated  int
	InlineSkipped  int
	InlineFailed   int
	SummaryNoteID  int
	CommitStatus   string
	ArtifactsWritten []string
	Notes          []string
}

type Publisher interface {
	Publish(ctx context.Context, rep *report.Report) (Outcome, error)
}

func NewGitLab(cl *gitlab.Client, st *store.Store, cfg config.Publish, log *slog.Logger) Publisher
func WriteArtifacts(rep *report.Report, cfg config.Artifacts) ([]string, error)
func FindingBody(f model.Finding) string
func SummaryBody(rep *report.Report) string
const SummaryMarker = "<!-- crev:summary -->"
```

- [ ] **Step 1: Write the failing body tests**

`body_test.go` asserts `FindingBody` renders: a heading with severity and category; the description; each evidence span as a fenced block labelled with `path:startLine-endLine`; the suggestion as a fenced `suggestion` block when present; a confidence line; and a trailer `<!-- crev:finding <fingerprint> -->` used for idempotency. Assert the fingerprint trailer is present and that no template value is left unrendered. `SummaryBody` starts with `SummaryMarker`, lists counts by severity, lists findings that were not eligible for inline placement under an explicit heading, and names skipped analyzers.

- [ ] **Step 2: Write the failing publisher tests**

`gitlab_test.go` runs against an `httptest` server that records requests:
- For an inline-eligible finding on an added line, one `POST .../discussions` is made whose form body carries `position[base_sha]`, `position[start_sha]`, `position[head_sha]`, `position[new_path]`, `position[old_path]`, `position[position_type]=text` and `position[new_line]`, and does **not** carry `position[old_line]`. Assert every field value.
- For a finding on a removed line, `position[old_line]` is sent and `position[new_line]` is absent.
- A 400 response whose body mentions the line not being part of the diff results in the finding being moved to the summary and counted in `InlineSkipped`, not `InlineFailed`, and the run continues.
- A finding whose fingerprint is already recorded in the store for this MR is skipped without an HTTP call.
- A successful creation is recorded in the store with the returned discussion id.
- The summary note is created when the store has no note id, and updated with `PUT .../notes/{id}` when it does; the update request body starts with `SummaryMarker`.
- A commit status is posted to `POST /projects/:id/statuses/:sha` with `name=crev`, `state=success` when the report does not exceed the gate and `state=failed` when it does, and a `description` naming the counts.
- With `DryRun: true` no HTTP request is made, the outcome reports what would have happened, and nothing is written to the store.
- Artifact writing is independent of the API: with the API server unreachable, artifacts are still written and the error is reported in `Notes`.

`artifacts_test.go` asserts `WriteArtifacts` writes the three files into `cfg.Dir`, creates the directory when missing, returns the written paths, and that the Code Quality file passes the same assertions as Task 7 when read back.

Run: `go test ./internal/publish/ -v` — expected FAIL.

- [ ] **Step 3: Implement, run and commit**

Run: `go test ./internal/publish/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: publish inline discussions, summary note, commit status and artifacts"
```

---

### Task 20: Wire the CLI review command and doctor

**Files:**
- Create: `internal/app/app.go`, `internal/app/review.go`, `internal/app/doctor.go`
- Create: `cmd/crev/review.go`, `cmd/crev/doctor.go`, `cmd/crev/report.go`
- Create: `internal/app/review_test.go`, `internal/app/doctor_test.go`

**Interfaces:**
- Consumes: everything from Tasks 1-19.
- Produces:

```go
package app

type ReviewOptions struct {
	ConfigPath string
	Project    string
	MRIID      int
	DiffRange  string
	RepoRoot   string
	DryRun     bool
	Format     string
	Out        io.Writer
}

func Review(ctx context.Context, cfg *config.Config, opts ReviewOptions, log *slog.Logger) (*report.Report, publish.Outcome, error)
func ExitCode(rep *report.Report, failOn string) int

type DoctorResult struct {
	Checks []Check
	OK     bool
}

type Check struct {
	Name    string
	OK      bool
	Detail  string
	Skipped bool
}

func Doctor(ctx context.Context, cfg *config.Config, log *slog.Logger) DoctorResult
```

- [ ] **Step 1: Write the failing tests**

`review_test.go` assembles the pipeline with fakes (fake LLM, stub context provider, analyzers list containing one fake analyzer, `httptest` GitLab, temp store, temp repository) and asserts:
- A local `--diff` run produces a report, writes artifacts, and makes no GitLab API call when no project is configured.
- An MR run ingests from GitLab, publishes, and returns an outcome.
- `ExitCode` returns 0 when the max severity is below the gate, 1 when it meets or exceeds it, and 2 for an execution error. Assert every gate value.
- Stages run in the documented order and a stage error aborts the run with a wrapped error naming the stage.
- `--dry-run` performs the full pipeline and no writes.
- Findings from the fake analyzer and the fake LLM both appear in the final report.

`doctor_test.go` asserts `Doctor` reports one check per configured analyzer (present, missing, or skipped), one for the LLM endpoint (using an `httptest` server for the models endpoint), one for the GitLab token and API reachability, one for the store path being writable, one for tree-sitter grammar availability, and one per enabled MCP provider; and that `OK` is false only when a non-optional check fails.

Run: `CGO_ENABLED=1 go test ./internal/app/ -v` — expected FAIL.

- [ ] **Step 2: Implement the wiring and commands**

`crev review` flags: `--project`, `--mr`, `--diff`, `--repo`, `--dry-run`, `--format text|json|markdown`, `--out`, `--fail-on`. When `--mr` is set, `--project` may come from configuration or `CI_PROJECT_PATH`; when `--diff` is set the run is local. Reject having both `--mr` and `--diff`.

`crev doctor` prints a table and exits 1 when not OK. `crev report` re-renders a stored report from a JSON file into markdown, codequality or sast, so a CI job can split analysis from publication.

- [ ] **Step 3: Run everything and commit**

Run: `CGO_ENABLED=1 go test ./... && CGO_ENABLED=1 go build ./... && ./bin/crev doctor --config configs/crev.yaml || true`
Expected: tests pass; doctor runs and reports missing analyzers as skipped rather than crashing.

```bash
git add -A
git commit -m "feat: wire the review pipeline into the CLI with a doctor command"
```

---

### Task 21: Webhook server mode

**Files:**
- Create: `internal/server/server.go`, `internal/server/webhook.go`, `internal/server/queue.go`
- Create: `cmd/crev/serve.go`
- Create: `internal/server/webhook_test.go`, `internal/server/queue_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Consumes: `app.Review`, `config.Config`.
- Produces:

```go
package server

type Config struct {
	Addr           string
	SecretTokenEnv string
	Workers        int
	QueueSize      int
	ShutdownGrace  time.Duration
}

type Server struct{ /* ... */ }

func New(cfg Config, appCfg *config.Config, runner Runner, log *slog.Logger) (*Server, error)
type Runner func(ctx context.Context, project string, mrIID int) error
func (s *Server) Handler() http.Handler
func (s *Server) Run(ctx context.Context) error
```

- [ ] **Step 1: Write the failing tests**

`webhook_test.go` against `Handler()`:
- A `merge_request` event with action `open` enqueues one job carrying the project path from `project.path_with_namespace` and `object_attributes.iid`.
- Actions `update` and `reopen` enqueue; `close`, `merge` and `approved` do not.
- A missing or wrong `X-Gitlab-Token` header returns 401 and enqueues nothing; comparison uses `hmac.Equal`-style constant-time comparison over the raw bytes.
- A non-JSON body returns 400.
- An unknown `object_kind` returns 200 and enqueues nothing, because GitLab retries non-2xx responses.
- A duplicate event for the same project, MR and `last_commit.id` within the dedup window is enqueued once.
- A full queue returns 503 and records a note.
- `GET /healthz` returns 200 with a JSON body naming the version.
- The handler returns before the review runs, so the response is not blocked on the pipeline; assert by having the runner block on a channel.

`queue_test.go` asserts the worker pool runs jobs with bounded concurrency, that a panicking job is recovered and the worker survives, and that `Run` returns after the context is cancelled and in-flight jobs complete within the grace period.

Run: `go test ./internal/server/ -v` — expected FAIL.

- [ ] **Step 2: Implement, run and commit**

`cmd/crev/serve.go` adds `crev serve` with `--addr`, `--workers`, `--queue-size`. The secret token is read from the environment variable named by `SecretTokenEnv`, defaulting to `CREV_WEBHOOK_SECRET`; an empty token is a startup error.

Run: `go test ./internal/server/ -v` — expected PASS.

```bash
git add -A
git commit -m "feat: add webhook server mode with token verification and a bounded queue"
```

---

### Task 22: Packaging, CI template and documentation

**Files:**
- Create: `deploy/Dockerfile`, `deploy/gitlab-ci-template.yml`, `deploy/docker-compose.yml`
- Create: `README.md`, `docs/configuration.md`, `docs/gitlab-setup.md`, `docs/models.md`, `docs/extending.md`
- Modify: `Makefile`

**Interfaces:**
- Consumes: the finished binary and configuration surface.
- Produces: a runnable image and a drop-in CI template.

- [ ] **Step 1: Write the Dockerfile**

Multi-stage. Builder stage from `golang:1.26` with `CGO_ENABLED=1` and `apt-get install -y --no-install-recommends build-essential`, building `/out/crev`. Runtime stage from `debian:stable-slim` installing the analyzers that are packaged (`clang-tidy`, `clang-format`, `cppcheck`, `git`, `ca-certificates`, `python3-pip`) plus `pip install --no-cache-dir ruff mypy semgrep`, and Go and Rust analyzers only if a build arg requests them, because they need their toolchains. Document in a comment which analyzers are present in the image and which require a language-specific image. Run as a non-root user. `ENTRYPOINT ["/usr/local/bin/crev"]`.

Add `Makefile` targets `image` and `image-push` using `docker build -f deploy/Dockerfile`.

- [ ] **Step 2: Write the CI template**

`deploy/gitlab-ci-template.yml` defines a `crev_review` job that runs only on `merge_request_event`, sets `GIT_DEPTH: 0` so the base commit is available, calls `crev review --project "$CI_PROJECT_PATH" --mr "$CI_MERGE_REQUEST_IID"`, and declares:

```yaml
  artifacts:
    when: always
    paths:
      - crev-report.md
    reports:
      codequality: gl-code-quality-report.json
      sast: gl-crev-sast-report.json
```

Include a comment stating that the `sast` report is not rendered in the merge request widget below Ultimate and is present as a downloadable artifact, while `codequality` is rendered on Free and Premium. Variables documented: `CREV_GITLAB_TOKEN`, `CREV_LLM_API_KEY`, `CREV_LLM_BASE_URL`, `CREV_DRY_RUN`.

- [ ] **Step 3: Write the documentation**

`README.md`: what crev is, the seven-stage pipeline in one diagram, quick start for local review, CI usage, webhook usage, and an explicit statement of the quality mechanism (grounding, critic, dedup) with the reasoning that this is what allows small local models to be useful.

`docs/configuration.md`: every configuration field, its default and its effect, generated from `configs/crev.yaml` and kept in the same order.

`docs/gitlab-setup.md`: token scopes required (`api` for discussions and statuses), webhook creation with the secret token, the tier caveat for SAST, and how to confirm the SAST schema version against the running instance with `curl -s "$CI_API_V4_URL/version"` plus how to react if a report is rejected.

`docs/models.md`: recommended role-to-model assignment for GLM 5.2, Qwen3 8B-27B and DeepSeek 4 on vLLM, the structured-output mode to use, and how to tune `min_confidence` and `critic_enabled` when false positives are too high or recall is too low.

`docs/extending.md`: how to add an analyzer through configuration, how to add a rule pack, how to add a context provider, and how to point the MCP provider at CodeCortex with the exact `command`, `args` and `cwd`.

- [ ] **Step 4: Verify and commit**

Run: `CGO_ENABLED=1 go build ./... && go test ./... && docker build -f deploy/Dockerfile -t crev:dev .`
Expected: build and tests pass. If Docker is unavailable in your environment, state that in your report and verify the Dockerfile by inspection instead of claiming a successful build.

```bash
git add -A
git commit -m "docs: add packaging, CI template and operator documentation"
```
