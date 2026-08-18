package analyzers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

const missingBinary = "crev-no-such-analyzer-binary"

func runCommand(t *testing.T, cfg config.Analyzer, req Request, parse OutputParser) Result {
	t.Helper()
	if cfg.Format == "" {
		cfg.Format = "test"
	}
	if parse == nil {
		parse = identParser
	}
	as, err := FromConfig([]config.Analyzer{cfg}, ParserRegistry{cfg.Format: parse}, testLog())
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	res, err := as[0].Run(context.Background(), req)
	if err != nil && res.Err == nil {
		res.Err = err
	}
	if res.Analyzer == "" {
		res.Analyzer = cfg.Name
	}
	return res
}

func TestOptionalMissingBinaryIsSkipped(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:     "semgrep",
		Command:  missingBinary,
		Format:   "test",
		Optional: true,
	}, Request{}, func([]byte, []byte, Request) ([]model.Finding, error) {
		t.Error("parser must not run when the binary is missing")
		return nil, nil
	})
	if !res.Skipped {
		t.Error("Skipped = false, want true")
	}
	if res.Err != nil {
		t.Errorf("Err = %v, want nil", res.Err)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
	if res.Analyzer != "semgrep" {
		t.Errorf("Analyzer = %q, want semgrep", res.Analyzer)
	}
	if !strings.Contains(res.SkipReason, missingBinary) {
		t.Errorf("SkipReason = %q, want it to name %q", res.SkipReason, missingBinary)
	}
}

func TestRequiredMissingBinaryIsError(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:     "semgrep",
		Command:  missingBinary,
		Format:   "test",
		Optional: false,
	}, Request{}, nil)
	if res.Skipped {
		t.Error("Skipped = true, want false")
	}
	if res.Err == nil {
		t.Fatal("Err = nil, want missing-binary error")
	}
	if !strings.Contains(res.Err.Error(), missingBinary) {
		t.Errorf("Err = %v, want it to name %q", res.Err, missingBinary)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
	if res.Analyzer != "semgrep" {
		t.Errorf("Analyzer = %q, want semgrep", res.Analyzer)
	}
}

func TestFilesPlaceholderExpandsToOneArgumentPerFile(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "echo-files",
		Command: "/bin/sh",
		Args:    []string{"-c", `printf '%s\n' "$@"`, "sh", "--flag", "{{.Files}}", "--end"},
		Format:  "test",
	}, Request{Files: []string{"a.go", "b.go"}}, identParser)
	if res.Err != nil {
		t.Fatalf("Err = %v", res.Err)
	}
	if res.Skipped {
		t.Fatal("skipped unexpectedly")
	}
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %d, want 1", len(res.Findings))
	}
	got := strings.Split(res.Findings[0].Title, "\n")
	want := []string{"--flag", "a.go", "b.go", "--end"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("args echoed = %q, want %q", got, want)
	}
}

func TestFilesPlaceholderSubstringIsError(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "bad-template",
		Command: "/bin/sh",
		Args:    []string{"--files={{.Files}}"},
		Format:  "test",
	}, Request{Files: []string{"a.go"}}, identParser)
	if res.Err == nil {
		t.Fatal("Err = nil, want substring-placeholder error")
	}
	if !strings.Contains(res.Err.Error(), "{{.Files}}") {
		t.Errorf("Err = %v, want to mention the placeholder", res.Err)
	}
	if res.Analyzer != "bad-template" {
		t.Errorf("Analyzer = %q", res.Analyzer)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
}

func TestExitStatusOneIsSuccess(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "lint",
		Command: "/bin/sh",
		Args:    []string{"-c", "printf 'issue\\n'; exit 1"},
		Format:  "test",
	}, Request{}, identParser)
	if res.Err != nil {
		t.Fatalf("Err = %v, want nil (linters exit 1 when they report issues)", res.Err)
	}
	if res.Skipped {
		t.Fatal("skipped unexpectedly")
	}
	if len(res.Findings) != 1 || res.Findings[0].Title != "issue" {
		t.Errorf("findings = %v, want title issue", res.Findings)
	}
}

func TestExitStatusTwoIsErrorAndCarriesStderr(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "lint",
		Command: "/bin/sh",
		Args:    []string{"-c", "printf 'boom-diag\\n' >&2; exit 2"},
		Format:  "test",
	}, Request{}, identParser)
	if res.Err == nil {
		t.Fatal("Err = nil, want exit-status error")
	}
	msg := res.Err.Error()
	if !strings.Contains(msg, "2") {
		t.Errorf("Err = %q, want exit status 2", msg)
	}
	if !strings.Contains(msg, "boom-diag") {
		t.Errorf("Err = %q, want captured stderr", msg)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
	if res.Analyzer != "lint" {
		t.Errorf("Analyzer = %q", res.Analyzer)
	}
}

func TestStdoutOverCapIsError(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "flood",
		Command: "/bin/sh",
		Args:    []string{"-c", "dd if=/dev/zero bs=1048576 count=17 2>/dev/null"},
		Format:  "test",
		Timeout: config.Duration(10 * time.Second),
	}, Request{}, identParser)
	if res.Err == nil {
		t.Fatal("Err = nil, want stdout-cap error")
	}
	msg := res.Err.Error()
	if !strings.Contains(msg, "flood") {
		t.Errorf("Err = %q, want analyzer name", msg)
	}
	if !strings.Contains(msg, "16777216") && !strings.Contains(msg, "16") {
		t.Errorf("Err = %q, want the 16 MiB cap", msg)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
}

func TestStderrOverCapIsTruncated(t *testing.T) {
	var gotStderr []byte
	res := runCommand(t, config.Analyzer{
		Name:    "noisy",
		Command: "/bin/sh",
		Args:    []string{"-c", "dd if=/dev/zero bs=1048576 count=2 2>/dev/null | cat >&2"},
		Format:  "test",
		Timeout: config.Duration(10 * time.Second),
	}, Request{}, func(stdout, stderr []byte, req Request) ([]model.Finding, error) {
		gotStderr = append([]byte(nil), stderr...)
		return nil, nil
	})
	if res.Err != nil {
		t.Fatalf("Err = %v, want nil (stderr overflow is truncated, not an error)", res.Err)
	}
	if !bytes.Contains(gotStderr, []byte("truncated")) {
		t.Errorf("stderr missing truncation marker, len=%d", len(gotStderr))
	}
	if len(gotStderr) < 1<<20 {
		t.Errorf("stderr len = %d, want at least 1 MiB of captured output", len(gotStderr))
	}
}

func TestAnalyzerTimeoutWrapsDeadlineExceeded(t *testing.T) {
	start := time.Now()
	res := runCommand(t, config.Analyzer{
		Name:    "sleepy",
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 10"},
		Format:  "test",
		Timeout: config.Duration(80 * time.Millisecond),
	}, Request{}, identParser)
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("took %s, want to return soon after the 80ms timeout", elapsed)
	}
	if res.Err == nil {
		t.Fatal("Err = nil, want timeout error")
	}
	if !errors.Is(res.Err, context.DeadlineExceeded) {
		t.Errorf("Err = %v, want errors.Is(..., DeadlineExceeded)", res.Err)
	}
	if res.Analyzer != "sleepy" {
		t.Errorf("Analyzer = %q", res.Analyzer)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
}

func TestCallerDeadlineWinsOverAnalyzerTimeout(t *testing.T) {
	cfg := config.Analyzer{
		Name:    "sleepy",
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 10"},
		Format:  "test",
		Timeout: config.Duration(30 * time.Second),
	}
	as, err := FromConfig([]config.Analyzer{cfg}, testRegistry(), testLog())
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, runErr := as[0].Run(ctx, Request{})
	if runErr != nil && res.Err == nil {
		res.Err = runErr
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %s, want the caller's 80ms deadline to win", time.Since(start))
	}
	if !errors.Is(res.Err, context.DeadlineExceeded) {
		t.Errorf("Err = %v, want DeadlineExceeded", res.Err)
	}
}

func TestWorkDirAndEnvAreApplied(t *testing.T) {
	dir := t.TempDir()
	res := runCommand(t, config.Analyzer{
		Name:    "envwd",
		Command: "/bin/sh",
		Args:    []string{"-c", `printf '%s %s' "$CREV_ANALYZER_TEST" "$(pwd)"`},
		Format:  "test",
		Env:     []string{"CREV_ANALYZER_TEST=xyz"},
		WorkDir: dir,
	}, Request{}, identParser)
	if res.Err != nil {
		t.Fatalf("Err = %v", res.Err)
	}
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %v", res.Findings)
	}
	title := res.Findings[0].Title
	if !strings.HasPrefix(title, "xyz ") {
		t.Errorf("stdout = %q, want env prefix xyz", title)
	}
	gotDir := strings.TrimPrefix(title, "xyz ")
	wantDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		wantDir = dir
	}
	gotResolved, err := filepath.EvalSymlinks(gotDir)
	if err != nil {
		gotResolved = gotDir
	}
	if gotResolved != wantDir {
		t.Errorf("pwd = %q, want %q", gotResolved, wantDir)
	}
}

func TestParserErrorIsReturned(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "parsefail",
		Command: "true",
		Format:  "test",
	}, Request{}, func([]byte, []byte, Request) ([]model.Finding, error) {
		return nil, errors.New("bad output")
	})
	if res.Err == nil || !strings.Contains(res.Err.Error(), "bad output") {
		t.Errorf("Err = %v, want parser error", res.Err)
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil", res.Findings)
	}
}

func TestTrueSucceedsWithEmptyFindings(t *testing.T) {
	res := runCommand(t, config.Analyzer{
		Name:    "noop",
		Command: "true",
		Format:  "test",
	}, Request{RepoRoot: os.TempDir()}, identParser)
	if res.Err != nil {
		t.Fatalf("Err = %v", res.Err)
	}
	if res.Skipped {
		t.Fatal("skipped unexpectedly")
	}
	if res.Findings != nil {
		t.Errorf("Findings = %v, want nil (empty stdout)", res.Findings)
	}
}
