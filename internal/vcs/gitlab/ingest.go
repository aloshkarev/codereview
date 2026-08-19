package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/vcs/gitdiff"
)

const diffsPerPage = 100

// mrDiff is the per-file object from GET .../merge_requests/:iid/diffs.
// client-go's MergeRequestDiff has no Binary field; the API sometimes sets one.
type mrDiff struct {
	Diff        string `json:"diff"`
	NewPath     string `json:"new_path"`
	OldPath     string `json:"old_path"`
	NewFile     bool   `json:"new_file"`
	RenamedFile bool   `json:"renamed_file"`
	DeletedFile bool   `json:"deleted_file"`
	Binary      bool   `json:"binary"`
	Collapsed   bool   `json:"collapsed"`
	TooLarge    bool   `json:"too_large"`
}

// FetchMergeRequest loads one merge request and its file diffs into a ChangeSet.
// Unlike gitdiff.Ingest, this function marks vendored, generated and binary
// files instead of dropping them: the publisher needs to know a path was skipped.
func (c *Client) FetchMergeRequest(ctx context.Context, project string, iid int) (*model.ChangeSet, error) {
	mr, _, err := c.raw.MergeRequests.GetMergeRequest(project, int64(iid), nil, gogitlab.WithContext(ctx))
	if err != nil {
		return nil, wrapGitLabError("get merge request", err, c.token)
	}
	if mr == nil {
		return nil, fmt.Errorf("get merge request: empty response")
	}
	if mr.DiffRefs.BaseSha == "" || mr.DiffRefs.StartSha == "" || mr.DiffRefs.HeadSha == "" {
		return nil, fmt.Errorf("merge request %s!%d: diff_refs is incomplete (base_sha, start_sha, head_sha required)", project, iid)
	}
	diffs, err := c.mergeRequestDiffs(ctx, project, iid)
	if err != nil {
		return nil, err
	}
	files := make([]model.FileChange, 0, len(diffs))
	for _, d := range diffs {
		if d == nil {
			continue
		}
		fc, err := fileFromDiff(d)
		if err != nil {
			return nil, err
		}
		files = append(files, fc)
	}
	return &model.ChangeSet{
		Source:       "gitlab",
		ProjectPath:  project,
		MRIID:        int(mr.IID),
		Title:        mr.Title,
		Description:  mr.Description,
		SourceBranch: mr.SourceBranch,
		TargetBranch: mr.TargetBranch,
		Refs: model.DiffRefs{
			BaseSHA:  mr.DiffRefs.BaseSha,
			StartSHA: mr.DiffRefs.StartSha,
			HeadSHA:  mr.DiffRefs.HeadSha,
		},
		Files: files,
	}, nil
}

// MergeRequestState returns GitLab's state for one merge request
// (opened, closed, merged, locked). A 404 is an error, not "closed":
// the same status is returned when the merge request was deleted, when
// the token lost access, and when the project was renamed or transferred.
// Callers must fail-safe and keep store rows. Closed or merged is taken
// only from a 200 body. Any other error, including 401/403, is returned
// for the same fail-safe.
func (c *Client) MergeRequestState(ctx context.Context, project string, iid int) (string, error) {
	mr, _, err := c.raw.MergeRequests.GetMergeRequest(project, int64(iid), nil, gogitlab.WithContext(ctx))
	if err != nil {
		return "", annotate("get merge request state", err, c.token)
	}
	if mr == nil || strings.TrimSpace(mr.State) == "" {
		return "", fmt.Errorf("get merge request state: empty response")
	}
	return mr.State, nil
}

// InstanceVersion returns the GitLab instance version and revision.
func (c *Client) InstanceVersion(ctx context.Context) (string, string, error) {
	v, _, err := c.raw.Version.GetVersion(gogitlab.WithContext(ctx))
	if err != nil {
		return "", "", wrapGitLabError("get version", err, c.token)
	}
	if v == nil {
		return "", "", fmt.Errorf("get version: empty response")
	}
	return v.Version, v.Revision, nil
}

// mergeRequestDiffs pages GET .../merge_requests/:iid/diffs (the replacement
// for the deprecated non-paginated /changes endpoint). Collapsed or too_large
// files are a truncated payload: refuse rather than review a partial diff.
func (c *Client) mergeRequestDiffs(ctx context.Context, project string, iid int) ([]*mrDiff, error) {
	var all []*mrDiff
	page := int64(1)
	for {
		diffs, resp, err := c.getMergeRequestDiffsPage(ctx, project, iid, page)
		if err != nil {
			return nil, err
		}
		for _, d := range diffs {
			if d == nil {
				continue
			}
			if d.Collapsed || d.TooLarge {
				return nil, fmt.Errorf("merge request %s!%d: GitLab truncated the merge request diff; a partial diff cannot be reviewed safely", project, iid)
			}
		}
		all = append(all, diffs...)
		if resp == nil || resp.NextPage == 0 {
			return all, nil
		}
		if resp.NextPage == page {
			return nil, fmt.Errorf("merge request %s!%d: GitLab diffs pagination did not advance", project, iid)
		}
		page = resp.NextPage
	}
}

func (c *Client) getMergeRequestDiffsPage(ctx context.Context, project string, iid int, page int64) ([]*mrDiff, *gogitlab.Response, error) {
	path := fmt.Sprintf("projects/%s/merge_requests/%d/diffs", gogitlab.PathEscape(project), iid)
	opt := &gogitlab.ListMergeRequestDiffsOptions{
		ListOptions: gogitlab.ListOptions{Page: page, PerPage: diffsPerPage},
	}
	req, err := c.raw.NewRequest(http.MethodGet, path, opt, []gogitlab.RequestOptionFunc{gogitlab.WithContext(ctx)})
	if err != nil {
		return nil, nil, wrapGitLabError("new merge request diffs request", err, c.token)
	}
	var payload []*mrDiff
	resp, err := c.raw.Do(req, &payload)
	if err != nil {
		wrapped := annotate("list merge request diffs", err, c.token)
		var se *StatusError
		if errors.As(wrapped, &se) && se.StatusCode == http.StatusNotFound {
			return nil, nil, fmt.Errorf("list merge request diffs: GitLab 15.7 or newer is required (GET .../merge_requests/:iid/diffs): %w", wrapped)
		}
		return nil, nil, wrapped
	}
	return payload, resp, nil
}

func fileFromDiff(d *mrDiff) (model.FileChange, error) {
	fc := model.FileChange{
		OldPath: d.OldPath,
		NewPath: d.NewPath,
		Kind:    changeKind(d),
	}
	langPath := fc.NewPath
	if fc.Kind == model.ChangeDeleted || langPath == "" {
		langPath = fc.OldPath
	}
	fc.Language = model.DetectLanguage(langPath)
	fc.Vendored = gitdiff.IsVendored(fc.NewPath) || gitdiff.IsVendored(fc.OldPath)
	fc.Generated = gitdiff.IsGenerated(langPath, nil)
	if isBinaryChange(d) {
		fc.Binary = true
		return fc, nil
	}
	hunks, err := gitdiff.ParseHunks(d.Diff)
	if err != nil {
		return model.FileChange{}, fmt.Errorf("parse hunks for %s: %w", displayPath(fc), err)
	}
	fc.Hunks = hunks
	return fc, nil
}

func changeKind(d *mrDiff) model.ChangeKind {
	switch {
	case d.DeletedFile:
		return model.ChangeDeleted
	case d.NewFile:
		return model.ChangeAdded
	case d.RenamedFile:
		return model.ChangeRenamed
	default:
		return model.ChangeModified
	}
}

func isBinaryChange(d *mrDiff) bool {
	if d.Binary {
		return true
	}
	// GitLab's documented change object has no reliable binary field, so the
	// diff body prefix is inspected when the API encodes a binary file that way.
	return strings.HasPrefix(strings.TrimSpace(d.Diff), "Binary files ")
}

func displayPath(fc model.FileChange) string {
	if fc.NewPath != "" {
		return fc.NewPath
	}
	return fc.OldPath
}
