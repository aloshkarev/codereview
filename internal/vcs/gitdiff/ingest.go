package gitdiff

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"gitlab.local/tools/codereview/internal/model"
)

// Ingest runs git diff for a two-dot range and returns a ChangeSet.
// revRange must be A..B; a single revision is rejected.
func Ingest(ctx context.Context, repoRoot, revRange string, opts Options) (*model.ChangeSet, error) {
	a, b, err := splitRevRange(revRange)
	if err != nil {
		return nil, err
	}
	baseSHA, err := revParse(ctx, repoRoot, a)
	if err != nil {
		return nil, err
	}
	headSHA, err := revParse(ctx, repoRoot, b)
	if err != nil {
		return nil, err
	}
	raw, err := gitDiff(ctx, repoRoot, revRange)
	if err != nil {
		return nil, err
	}
	files, err := ParseUnified(strings.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse git diff: %w", err)
	}
	files, err = applyFilters(ctx, repoRoot, headSHA, files, opts)
	if err != nil {
		return nil, err
	}
	if opts.MaxFiles > 0 && len(files) > opts.MaxFiles {
		files = files[:opts.MaxFiles]
	}
	return &model.ChangeSet{
		Source:   "git",
		RepoRoot: repoRoot,
		Refs: model.DiffRefs{
			BaseSHA:  baseSHA,
			StartSHA: baseSHA,
			HeadSHA:  headSHA,
		},
		Files: files,
	}, nil
}

func splitRevRange(revRange string) (a, b string, err error) {
	if strings.Contains(revRange, "...") {
		return "", "", fmt.Errorf("rev range %q: expected A..B (two-dot) form", revRange)
	}
	a, b, ok := strings.Cut(revRange, "..")
	if !ok || a == "" || b == "" || strings.Contains(b, "..") {
		return "", "", fmt.Errorf("rev range %q: expected A..B (two-dot) form", revRange)
	}
	return a, b, nil
}

func revParse(ctx context.Context, repoRoot, rev string) (string, error) {
	out, err := runGit(ctx, repoRoot, "rev-parse", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitDiff(ctx context.Context, repoRoot, revRange string) (string, error) {
	return runGit(ctx, repoRoot, "diff", "--no-color", "--no-ext-diff", "-U3", "--find-renames", revRange)
}

func gitShowPrefix(ctx context.Context, repoRoot, sha, path string) ([]byte, error) {
	out, err := runGit(ctx, repoRoot, "show", sha+":"+path)
	if err != nil {
		return nil, err
	}
	b := []byte(out)
	if len(b) > 1024 {
		b = b[:1024]
	}
	return b, nil
}

func applyFilters(ctx context.Context, repoRoot, headSHA string, files []model.FileChange, opts Options) ([]model.FileChange, error) {
	out := make([]model.FileChange, 0, len(files))
	for _, f := range files {
		if f.Binary {
			continue
		}
		f.Vendored = IsVendored(f.NewPath) || IsVendored(f.OldPath)
		if f.Vendored && !opts.IncludeVendored {
			continue
		}
		path := f.NewPath
		if f.Kind == model.ChangeDeleted || path == "" {
			path = f.OldPath
		}
		var head []byte
		if f.Kind != model.ChangeDeleted {
			var err error
			head, err = gitShowPrefix(ctx, repoRoot, headSHA, path)
			if err != nil {
				return nil, err
			}
		}
		f.Generated = IsGenerated(path, head)
		if f.Generated && !opts.IncludeGenerated {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

func runGit(ctx context.Context, repoRoot string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", repoRoot}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", wrapGitError(args[0], err, stderr.Bytes())
	}
	return stdout.String(), nil
}

func wrapGitError(op string, err error, stderr []byte) error {
	if len(stderr) > 500 {
		stderr = stderr[:500]
	}
	if len(stderr) == 0 {
		return fmt.Errorf("git %s: %w", op, err)
	}
	return fmt.Errorf("git %s: %w: %s", op, err, stderr)
}
