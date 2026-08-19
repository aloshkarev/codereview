package publish

import (
	"fmt"
	"os"
	"path/filepath"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/report"
)

// WriteArtifacts writes Code Quality, SAST and Markdown reports using the T7
// renderers. The directory is created when missing. Artifact writing does not
// depend on GitLab being reachable.
func WriteArtifacts(rep *report.Report, cfg config.Artifacts) ([]string, error) {
	dir := cfg.Dir
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("publish artifacts: mkdir %s: %w", dir, err)
	}
	cqName := cfg.CodeQuality
	if cqName == "" {
		cqName = "gl-code-quality-report.json"
	}
	sastName := cfg.SAST
	if sastName == "" {
		sastName = "gl-crev-sast-report.json"
	}
	mdName := cfg.Markdown
	if mdName == "" {
		mdName = "crev-report.md"
	}
	schema := cfg.SASTSchemaVersion
	if schema == "" {
		schema = "15.2.1"
	}

	cq, err := report.CodeClimate(rep)
	if err != nil {
		return nil, fmt.Errorf("publish artifacts: codeclimate: %w", err)
	}
	sast, err := report.SAST(rep, schema)
	if err != nil {
		return nil, fmt.Errorf("publish artifacts: sast: %w", err)
	}
	md := report.Markdown(rep)

	paths := []string{
		filepath.Join(dir, cqName),
		filepath.Join(dir, sastName),
		filepath.Join(dir, mdName),
	}
	blobs := [][]byte{cq, sast, []byte(md)}
	for i, path := range paths {
		if err := os.WriteFile(path, blobs[i], 0o644); err != nil {
			return paths[:i], fmt.Errorf("publish artifacts: write %s: %w", path, err)
		}
	}
	return paths, nil
}
