package gitlab

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/vcs/gitdiff"
)

// mrDiff is the per-file object from GET .../merge_requests/:iid/changes.
// client-go's gitlab.Diff has no Binary field; the API sometimes sets one.
type mrDiff struct {
	Diff        string `json:"diff"`
	NewPath     string `json:"new_path"`
	OldPath     string `json:"old_path"`
	NewFile     bool   `json:"new_file"`
	RenamedFile bool   `json:"renamed_file"`
	DeletedFile bool   `json:"deleted_file"`
	Binary      bool   `json:"binary"`
}

type mrChanges struct {
	Changes  []*mrDiff `json:"changes"`
	Overflow bool      `json:"overflow"`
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
	diffs, err := c.mergeRequestChanges(ctx, project, iid)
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

// mergeRequestChanges hits the same HTTP resource as
// MergeRequestsService.GetMergeRequestChanges, which is deprecated in
// client-go v2.58.1 in favour of ListMergeRequestDiffs. The typed method
// unmarshals into MergeRequest, which no longer has a Changes field, so the
// JSON array would be discarded. Completeness stays that of the non-paginated
// /changes endpoint.
func (c *Client) mergeRequestChanges(ctx context.Context, project string, iid int) ([]*mrDiff, error) {
	payload, err := c.getMergeRequestChanges(ctx, project, iid, false)
	if err != nil {
		return nil, err
	}
	if !payload.Overflow {
		return payload.Changes, nil
	}
	slog.Info("gitlab truncated the merge request diff; retrying with access_raw_diffs=true to bypass ordinary diff size limits",
		"project", project, "iid", iid)
	payload, err = c.getMergeRequestChanges(ctx, project, iid, true)
	if err != nil {
		return nil, err
	}
	if payload.Overflow {
		return nil, fmt.Errorf("merge request %s!%d: GitLab truncated the merge request diff; a partial diff cannot be reviewed safely", project, iid)
	}
	return payload.Changes, nil
}

func (c *Client) getMergeRequestChanges(ctx context.Context, project string, iid int, accessRawDiffs bool) (*mrChanges, error) {
	path := fmt.Sprintf("projects/%s/merge_requests/%d/changes", gogitlab.PathEscape(project), iid)
	var opt any
	if accessRawDiffs {
		opt = &gogitlab.GetMergeRequestChangesOptions{AccessRawDiffs: gogitlab.Ptr(true)}
	}
	req, err := c.raw.NewRequest(http.MethodGet, path, opt, []gogitlab.RequestOptionFunc{gogitlab.WithContext(ctx)})
	if err != nil {
		return nil, wrapGitLabError("new merge request changes request", err, c.token)
	}
	var payload mrChanges
	if _, err := c.raw.Do(req, &payload); err != nil {
		return nil, wrapGitLabError("get merge request changes", err, c.token)
	}
	return &payload, nil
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
