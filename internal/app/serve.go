package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"gitlab.local/tools/codereview/internal/config"
)

// ErrNoCheckout means the webhook's project is not mapped to a local tree.
var ErrNoCheckout = errors.New("no checkout mapped")

// ResolveServeRepoRoot returns the local tree for a webhook project.
// server.projects[project] wins. If that map has no entry, gitlab.project
// matching the webhook is the single-project case and resolves to "."
// (the directory the process was started in). Anything else is refused:
// the server must not index some other working tree.
func ResolveServeRepoRoot(cfg *config.Config, project string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("review: nil config")
	}
	project = strings.TrimSpace(project)
	if project == "" {
		return "", fmt.Errorf("review: empty project: %w", ErrNoCheckout)
	}
	if root, ok := cfg.Server.Projects[project]; ok {
		if strings.TrimSpace(root) == "" {
			return "", fmt.Errorf("review: server.projects[%q] is empty: %w", project, ErrNoCheckout)
		}
		return root, nil
	}
	if gp := strings.TrimSpace(cfg.GitLab.Project); gp != "" && gp == project {
		return ".", nil
	}
	return "", fmt.Errorf("review: no checkout mapped for project %q; set server.projects[%q] or set gitlab.project to this repository when serving a single checkout: %w", project, project, ErrNoCheckout)
}

// CheckCheckout confirms root exists and is a directory. Stat is done at
// job time so a mapped path that disappeared after startup still refuses
// rather than falling through to cwd.
func CheckCheckout(root string) error {
	if strings.TrimSpace(root) == "" {
		return fmt.Errorf("review: checkout path is empty: %w", ErrNoCheckout)
	}
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("review: checkout %s: %w", root, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("review: checkout %s is not a directory: %w", root, ErrNoCheckout)
	}
	return nil
}

// ServeReview is the production webhook runner. It resolves a checkout for
// the webhook's project, refuses when it cannot, and never calls Review
// with an implicit working directory.
func ServeReview(ctx context.Context, cfg *config.Config, project string, mrIID int, deps Deps, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	root, err := ResolveServeRepoRoot(cfg, project)
	if err != nil {
		return refuseServeReview(ctx, deps, log, project, mrIID, err)
	}
	if err := CheckCheckout(root); err != nil {
		return refuseServeReview(ctx, deps, log, project, mrIID, err)
	}
	_, _, err = Review(ctx, cfg, ReviewOptions{
		Project:         project,
		MRIID:           mrIID,
		RepoRoot:        root,
		RequireRepoRoot: true,
		Deps:            deps,
	}, log)
	if err != nil {
		return fmt.Errorf("review %s!%d: %w", project, mrIID, err)
	}
	return nil
}

func refuseServeReview(ctx context.Context, deps Deps, log *slog.Logger, project string, mrIID int, cause error) error {
	log.Error("review refused", "project", project, "mr_iid", mrIID, "err", cause)
	if deps.GitLab != nil {
		note := fmt.Sprintf("crev refused this review: no local checkout is configured for project %s. Map it in server.projects or set gitlab.project to this repository when serving a single checkout.", project)
		if _, nerr := deps.GitLab.CreateMergeRequestNote(ctx, project, mrIID, note); nerr != nil {
			log.Error("review refused; failed to notify merge request", "project", project, "mr_iid", mrIID, "err", nerr)
		}
	}
	return fmt.Errorf("review %s!%d: %w", project, mrIID, cause)
}
