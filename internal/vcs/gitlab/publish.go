package gitlab

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"
)

// StatusError preserves the HTTP status after wrapGitLabError. When the
// token appears in the library error, wrapGitLabError drops %w, so callers
// cannot errors.As to *gogitlab.ErrorResponse; they can still errors.As to
// *StatusError.
type StatusError struct {
	Op         string
	StatusCode int
	err        error
}

func (e *StatusError) Error() string {
	if e == nil || e.err == nil {
		return "gitlab: status error"
	}
	return e.err.Error()
}

func (e *StatusError) Unwrap() error { return e.err }

func annotate(op string, err error, token string) error {
	if err == nil {
		return nil
	}
	se := &StatusError{Op: op}
	var er *gogitlab.ErrorResponse
	if errors.As(err, &er) {
		se.StatusCode = er.StatusCode
	}
	wrapped := wrapGitLabError(op, err, token)
	if token != "" && strings.Contains(wrapped.Error(), token) {
		wrapped = fmt.Errorf("%s: %s", op, strings.ReplaceAll(wrapped.Error(), token, "[redacted]"))
	}
	se.err = wrapped
	if se.StatusCode != 0 {
		return se
	}
	return wrapped
}

func (c *Client) CreateMergeRequestDiscussion(ctx context.Context, project string, mrIID int, body string, pos *gogitlab.PositionOptions) (discussionID string, noteID int, err error) {
	d, _, err := c.raw.Discussions.CreateMergeRequestDiscussion(project, int64(mrIID), &gogitlab.CreateMergeRequestDiscussionOptions{
		Body:     gogitlab.Ptr(body),
		Position: pos,
	}, gogitlab.WithContext(ctx))
	if err != nil {
		return "", 0, annotate("create mr discussion", err, c.token)
	}
	id, note := discussionIDs(d)
	if id == "" || note == 0 {
		return "", 0, fmt.Errorf("create mr discussion: GitLab returned empty ids")
	}
	return id, note, nil
}

func (c *Client) UpdateMergeRequestDiscussionNote(ctx context.Context, project string, mrIID int, discussionID string, noteID int, body string, resolved *bool) error {
	opt := &gogitlab.UpdateMergeRequestDiscussionNoteOptions{Body: gogitlab.Ptr(body)}
	if resolved != nil {
		opt.Resolved = resolved
	}
	_, _, err := c.raw.Discussions.UpdateMergeRequestDiscussionNote(project, int64(mrIID), discussionID, int64(noteID), opt, gogitlab.WithContext(ctx))
	if err != nil {
		return annotate("update mr discussion note", err, c.token)
	}
	return nil
}

func (c *Client) ResolveMergeRequestDiscussion(ctx context.Context, project string, mrIID int, discussionID string, resolved bool) error {
	_, _, err := c.raw.Discussions.ResolveMergeRequestDiscussion(project, int64(mrIID), discussionID, &gogitlab.ResolveMergeRequestDiscussionOptions{
		Resolved: gogitlab.Ptr(resolved),
	}, gogitlab.WithContext(ctx))
	if err != nil {
		return annotate("resolve mr discussion", err, c.token)
	}
	return nil
}

func (c *Client) ListMergeRequestDiscussions(ctx context.Context, project string, mrIID int) ([]*gogitlab.Discussion, error) {
	var all []*gogitlab.Discussion
	page := int64(1)
	for {
		ds, resp, err := c.raw.Discussions.ListMergeRequestDiscussions(project, int64(mrIID), &gogitlab.ListMergeRequestDiscussionsOptions{
			ListOptions: gogitlab.ListOptions{Page: page, PerPage: 100},
		}, gogitlab.WithContext(ctx))
		if err != nil {
			return nil, annotate("list mr discussions", err, c.token)
		}
		all = append(all, ds...)
		if resp == nil || resp.NextPage == 0 {
			return all, nil
		}
		if resp.NextPage == page {
			return nil, fmt.Errorf("list mr discussions: GitLab discussions pagination did not advance")
		}
		page = resp.NextPage
	}
}

func (c *Client) CreateMergeRequestNote(ctx context.Context, project string, mrIID int, body string) (int, error) {
	n, _, err := c.raw.Notes.CreateMergeRequestNote(project, int64(mrIID), &gogitlab.CreateMergeRequestNoteOptions{
		Body: gogitlab.Ptr(body),
	}, gogitlab.WithContext(ctx))
	if err != nil {
		return 0, annotate("create mr note", err, c.token)
	}
	if n == nil || n.ID == 0 {
		return 0, fmt.Errorf("create mr note: GitLab returned empty id")
	}
	return int(n.ID), nil
}

func (c *Client) UpdateMergeRequestNote(ctx context.Context, project string, mrIID int, noteID int, body string) error {
	_, _, err := c.raw.Notes.UpdateMergeRequestNote(project, int64(mrIID), int64(noteID), &gogitlab.UpdateMergeRequestNoteOptions{
		Body: gogitlab.Ptr(body),
	}, gogitlab.WithContext(ctx))
	if err != nil {
		return annotate("update mr note", err, c.token)
	}
	return nil
}

func (c *Client) SetCommitStatus(ctx context.Context, project, sha, state, name, description string) error {
	st := gogitlab.BuildStateValue(state)
	_, _, err := c.raw.Commits.SetCommitStatus(project, sha, &gogitlab.SetCommitStatusOptions{
		State:       st,
		Name:        gogitlab.Ptr(name),
		Description: gogitlab.Ptr(description),
	}, gogitlab.WithContext(ctx))
	if err != nil {
		return annotate("set commit status", err, c.token)
	}
	return nil
}

func discussionIDs(d *gogitlab.Discussion) (string, int) {
	if d == nil {
		return "", 0
	}
	var note int
	if len(d.Notes) > 0 && d.Notes[0] != nil {
		note = int(d.Notes[0].ID)
	}
	return d.ID, note
}

// MarkerHit is the GitLab discussion recovered by FingerprintMarker search.
type MarkerHit struct {
	DiscussionID string
	NoteID       int
	Resolved     bool
}

func FindDiscussionMarker(discussions []*gogitlab.Discussion, marker string) (MarkerHit, bool) {
	if marker == "" {
		return MarkerHit{}, false
	}
	for _, d := range discussions {
		if d == nil {
			continue
		}
		for _, n := range d.Notes {
			if n != nil && strings.Contains(n.Body, marker) {
				return MarkerHit{
					DiscussionID: d.ID,
					NoteID:       int(n.ID),
					Resolved:     n.Resolved,
				}, true
			}
		}
	}
	return MarkerHit{}, false
}
