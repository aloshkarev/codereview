package analyzers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

const (
	defaultTimeout    = 120 * time.Second
	stdoutCap         = 16 << 20
	stderrCap         = 1 << 20
	stderrMessageCap  = 8 << 10
	filesPlaceholder  = "{{.Files}}"
	stderrTruncMarker = "\n...[stderr truncated]...\n"
)

var errStdoutCap = errors.New("stdout cap exceeded")

type commandAnalyzer struct {
	cfg              config.Analyzer
	parse            OutputParser
	log              *slog.Logger
	successExitCodes []int
}

func newCommandAnalyzer(cfg config.Analyzer, parse OutputParser, log *slog.Logger) *commandAnalyzer {
	if log == nil {
		log = slog.Default()
	}
	return &commandAnalyzer{
		cfg:              cfg,
		parse:            parse,
		log:              log,
		successExitCodes: []int{0, 1},
	}
}

func (a *commandAnalyzer) Name() string { return a.cfg.Name }

func (a *commandAnalyzer) Supports(lang model.Language) bool {
	if len(a.cfg.Languages) == 0 {
		return true
	}
	want := string(lang)
	for _, l := range a.cfg.Languages {
		if l == want {
			return true
		}
	}
	return false
}

func (a *commandAnalyzer) Run(ctx context.Context, req Request) (res Result, err error) {
	start := time.Now()
	res.Analyzer = a.cfg.Name
	res.Required = !a.cfg.Optional
	defer func() { res.Duration = time.Since(start) }()

	path, lookErr := exec.LookPath(a.cfg.Command)
	if lookErr != nil {
		if a.cfg.Optional {
			res.Skipped = true
			res.SkipReason = fmt.Sprintf("binary %q not found", a.cfg.Command)
			a.log.Debug("analyzer skipped", "analyzer", a.cfg.Name, "reason", res.SkipReason)
			return res, nil
		}
		res.Err = fmt.Errorf("analyzer %s: binary %q not found: %w", a.cfg.Name, a.cfg.Command, lookErr)
		return res, nil
	}

	args, expErr := expandArgs(a.cfg.Args, req.Files)
	if expErr != nil {
		res.Err = fmt.Errorf("analyzer %s: %w", a.cfg.Name, expErr)
		return res, nil
	}

	stdout, stderr, runErr := a.execute(ctx, path, args, req)
	if runErr != nil {
		res.Err = runErr
		return res, nil
	}

	findings, parseErr := a.parse(stdout, stderr, req)
	if parseErr != nil {
		res.Err = fmt.Errorf("analyzer %s: parse %s: %w", a.cfg.Name, a.cfg.Format, parseErr)
		return res, nil
	}
	res.Findings = findings
	return res, nil
}

func (a *commandAnalyzer) execute(ctx context.Context, path string, args []string, req Request) ([]byte, []byte, error) {
	timeout := time.Duration(a.cfg.Timeout)
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, args...)
	configureProcessGroup(cmd)
	cmd.Dir = a.cfg.WorkDir
	if cmd.Dir == "" {
		cmd.Dir = req.RepoRoot
	}
	if len(a.cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), a.cfg.Env...)
	}

	stdout := &cappedWriter{limit: stdoutCap}
	stderr := &truncatingWriter{limit: stderrCap, marker: stderrTruncMarker}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if stdout.exceeded {
		return nil, stderr.bytes(), fmt.Errorf("analyzer %s: stdout exceeded %d-byte cap", a.cfg.Name, stdoutCap)
	}
	// A run that completed successfully counts as success even when the deadline
	// expired while its exit status was being collected. Reporting a timeout
	// there would discard findings the analyzer had already written.
	if runErr != nil && runCtx.Err() != nil {
		return nil, stderr.bytes(), fmt.Errorf("analyzer %s: %w", a.cfg.Name, runCtx.Err())
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && a.isSuccessExit(exitErr.ExitCode()) {
			return stdout.bytes(), stderr.bytes(), nil
		}
		if errors.As(runErr, &exitErr) {
			return nil, stderr.bytes(), fmt.Errorf("analyzer %s: exit status %d: %s", a.cfg.Name, exitErr.ExitCode(), stderrForError(stderr.bytes()))
		}
		return nil, stderr.bytes(), fmt.Errorf("analyzer %s: %w", a.cfg.Name, runErr)
	}
	return stdout.bytes(), stderr.bytes(), nil
}

func (a *commandAnalyzer) isSuccessExit(code int) bool {
	for _, c := range a.successExitCodes {
		if c == code {
			return true
		}
	}
	return false
}

// {{.Files}} is a literal token, not a text/template action. A substring match
// is a misconfiguration and must fail rather than half-expand.
func expandArgs(args, files []string) ([]string, error) {
	out := make([]string, 0, len(args)+len(files))
	for _, arg := range args {
		if arg == filesPlaceholder {
			out = append(out, files...)
			continue
		}
		if strings.Contains(arg, filesPlaceholder) {
			return nil, fmt.Errorf("argument %q contains %s as a substring; use %s as a whole argument", arg, filesPlaceholder, filesPlaceholder)
		}
		out = append(out, arg)
	}
	return out, nil
}

func stderrForError(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	s := string(b)
	if len(s) <= stderrMessageCap {
		return s
	}
	return s[:stderrMessageCap] + stderrTruncMarker
}

type cappedWriter struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if w.exceeded {
		return 0, errStdoutCap
	}
	room := w.limit - w.buf.Len()
	if len(p) <= room {
		n, err := w.buf.Write(p)
		if err != nil {
			return n, fmt.Errorf("stdout buffer: %w", err)
		}
		return n, nil
	}
	if room > 0 {
		if _, err := w.buf.Write(p[:room]); err != nil {
			return 0, fmt.Errorf("stdout buffer: %w", err)
		}
	}
	w.exceeded = true
	return room, errStdoutCap
}

func (w *cappedWriter) bytes() []byte { return w.buf.Bytes() }

type truncatingWriter struct {
	buf       bytes.Buffer
	limit     int
	marker    string
	truncated bool
}

func (w *truncatingWriter) Write(p []byte) (int, error) {
	if w.truncated {
		return len(p), nil
	}
	room := w.limit - w.buf.Len()
	if len(p) <= room {
		n, err := w.buf.Write(p)
		if err != nil {
			return n, fmt.Errorf("stderr buffer: %w", err)
		}
		return n, nil
	}
	if room > 0 {
		if _, err := w.buf.Write(p[:room]); err != nil {
			return 0, fmt.Errorf("stderr buffer: %w", err)
		}
	}
	if _, err := w.buf.WriteString(w.marker); err != nil {
		return 0, fmt.Errorf("stderr buffer: %w", err)
	}
	w.truncated = true
	return len(p), nil
}

func (w *truncatingWriter) bytes() []byte { return w.buf.Bytes() }
