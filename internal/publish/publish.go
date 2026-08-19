package publish

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

// Outcome reports what Publish did (or would do, in dry-run).
type Outcome struct {
	InlineCreated    int
	InlineUpdated    int
	InlineSkipped    int
	InlineResolved   int
	InlineFailed     int
	SummaryNoteID    int
	CommitStatus     string
	ArtifactsWritten []string
	Notes            []string
}

// Publisher posts a report to GitLab (or a test double).
type Publisher interface {
	Publish(ctx context.Context, rep *report.Report) (Outcome, error)
}

type gitLabPublisher struct {
	cl  *gitlab.Client
	st  *store.Store
	cfg config.Publish
	log *slog.Logger
}

// NewGitLab constructs the T19 publisher. cl and st must be non-nil unless
// cfg.DryRun is set; artifacts still require a report.
func NewGitLab(cl *gitlab.Client, st *store.Store, cfg config.Publish, log *slog.Logger) Publisher {
	if log == nil {
		log = slog.Default()
	}
	return &gitLabPublisher{cl: cl, st: st, cfg: cfg, log: log}
}

func (p *gitLabPublisher) Publish(ctx context.Context, rep *report.Report) (Outcome, error) {
	var out Outcome
	if rep == nil {
		return out, fmt.Errorf("publish: nil report")
	}
	paths, err := WriteArtifacts(rep, p.cfg.Artifacts)
	out.ArtifactsWritten = paths
	if err != nil {
		return out, err
	}

	if p.cfg.InlineEnabled() {
		if err := p.publishInline(ctx, rep, &out); err != nil {
			out.Notes = appendUnique(out.Notes, err.Error())
			_ = p.publishSummary(ctx, rep, &out)
			_ = p.publishStatus(ctx, rep, &out)
			return out, err
		}
	}

	if err := p.publishSummary(ctx, rep, &out); err != nil {
		out.Notes = appendUnique(out.Notes, err.Error())
		_ = p.publishStatus(ctx, rep, &out)
		return out, err
	}
	if err := p.publishStatus(ctx, rep, &out); err != nil {
		out.Notes = appendUnique(out.Notes, err.Error())
		return out, err
	}
	return out, nil
}

func (p *gitLabPublisher) publishInline(ctx context.Context, rep *report.Report, out *Outcome) error {
	intended := make([]model.Finding, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		if inlineIntended(f) {
			intended = append(intended, f)
		}
	}
	in := store.DecideInput{
		ProjectPath: rep.ProjectPath,
		MRIID:       rep.MRIID,
		HeadSHA:     rep.Refs.HeadSHA,
		Findings:    intended,
	}
	var decs []store.Decision
	var err error
	if p.cfg.DryRun {
		decs, err = p.st.Decide(ctx, in)
	} else {
		decs, err = p.st.DecideAndClaim(ctx, in)
	}
	if err != nil {
		return fmt.Errorf("publish decide: %w", err)
	}
	for _, d := range decs {
		if err := p.handleDecision(ctx, rep, d, out); err != nil {
			return err
		}
	}
	return nil
}

func (p *gitLabPublisher) handleDecision(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome) error {
	switch d.Action {
	case store.ActionPost:
		return p.handlePost(ctx, rep, d, out)
	case store.ActionUpdate:
		return p.handleUpdate(ctx, rep, d, out)
	case store.ActionSkip:
		out.InlineSkipped++
		return nil
	case store.ActionResolve:
		return p.handleResolve(ctx, rep, d, out)
	case store.ActionReconcile:
		return p.handleReconcile(ctx, rep, d, out)
	default:
		return fmt.Errorf("publish: unhandled action %q", d.Action)
	}
}

func (p *gitLabPublisher) handlePost(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome) error {
	if p.cfg.DryRun {
		out.InlineCreated++
		return nil
	}
	body := FindingBody(d.Finding)
	id, note, err := p.cl.CreateMergeRequestDiscussion(ctx, rep.ProjectPath, rep.MRIID, body, discussionPosition(rep, d.Finding))
	if err != nil {
		if isLineNotInDiff(err) {
			out.InlineSkipped++
			out.Notes = appendUnique(out.Notes, "inline skipped: line not in diff")
			return nil
		}
		if isFatal(err, false) {
			return fmt.Errorf("publish post: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		return nil
	}
	if err := p.record(ctx, rep, d.Finding, id, note); err != nil {
		return fmt.Errorf("publish post confirm: %w", err)
	}
	out.InlineCreated++
	return nil
}

func (p *gitLabPublisher) handleUpdate(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome) error {
	if p.cfg.DryRun {
		out.InlineUpdated++
		return nil
	}
	body := FindingBody(d.Finding)
	unresolved := false
	err := p.cl.UpdateMergeRequestDiscussionNote(ctx, rep.ProjectPath, rep.MRIID, d.Previous.DiscussionID, d.Previous.NoteID, body, &unresolved)
	if err != nil {
		if isFatal(err, true) {
			return fmt.Errorf("publish update: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		return nil
	}
	if err := p.record(ctx, rep, d.Finding, d.Previous.DiscussionID, d.Previous.NoteID); err != nil {
		return fmt.Errorf("publish update confirm: %w", err)
	}
	out.InlineUpdated++
	return nil
}

func (p *gitLabPublisher) handleResolve(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome) error {
	fp := d.Previous.Fingerprint
	if p.cfg.DryRun {
		out.InlineResolved++
		return nil
	}
	err := p.cl.ResolveMergeRequestDiscussion(ctx, rep.ProjectPath, rep.MRIID, d.Previous.DiscussionID, true)
	if err != nil {
		if isFatal(err, true) {
			return fmt.Errorf("publish resolve: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		return nil
	}
	if err := p.st.ConfirmResolved(ctx, rep.ProjectPath, rep.MRIID, fp); err != nil {
		return fmt.Errorf("publish resolve confirm: %w", err)
	}
	out.InlineResolved++
	return nil
}

func (p *gitLabPublisher) handleReconcile(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome) error {
	fp := d.Previous.Fingerprint
	if fp == "" {
		fp = d.Finding.Fingerprint
	}
	present := d.Finding.Fingerprint != ""
	if p.cfg.DryRun {
		if present {
			out.InlineCreated++
		} else {
			out.InlineResolved++
		}
		return nil
	}
	list, err := p.cl.ListMergeRequestDiscussions(ctx, rep.ProjectPath, rep.MRIID)
	if err != nil {
		if isFatal(err, false) {
			return fmt.Errorf("publish reconcile list: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		return nil
	}
	id, note, found := gitlab.FindDiscussionMarker(list, store.FingerprintMarker(fp))
	switch {
	case present && found:
		f := d.Finding
		if err := p.record(ctx, rep, f, id, note); err != nil {
			return fmt.Errorf("publish reconcile confirm: %w", err)
		}
		out.InlineUpdated++
		return nil
	case present && !found:
		return p.handlePost(ctx, rep, d, out)
	case !present && found:
		if err := p.cl.ResolveMergeRequestDiscussion(ctx, rep.ProjectPath, rep.MRIID, id, true); err != nil {
			if isFatal(err, true) {
				return fmt.Errorf("publish reconcile resolve: %w", err)
			}
			out.InlineFailed++
			out.Notes = appendUnique(out.Notes, err.Error())
			return nil
		}
		if err := p.st.ConfirmResolved(ctx, rep.ProjectPath, rep.MRIID, fp); err != nil {
			return fmt.Errorf("publish reconcile confirm resolve: %w", err)
		}
		out.InlineResolved++
		return nil
	default:
		if err := p.st.ConfirmResolved(ctx, rep.ProjectPath, rep.MRIID, fp); err != nil {
			return fmt.Errorf("publish reconcile confirm missing: %w", err)
		}
		out.InlineResolved++
		return nil
	}
}

func (p *gitLabPublisher) record(ctx context.Context, rep *report.Report, f model.Finding, discussionID string, noteID int) error {
	line := f.Line
	if line == 0 {
		line = f.OldLine
	}
	return p.st.RecordPublished(ctx, store.PublishedFinding{
		Fingerprint:  f.Fingerprint,
		ProjectPath:  rep.ProjectPath,
		MRIID:        rep.MRIID,
		DiscussionID: discussionID,
		NoteID:       noteID,
		Path:         f.Path,
		Line:         line,
		Severity:     f.Severity,
		PublishedAt:  time.Now(),
		HeadSHA:      rep.Refs.HeadSHA,
	})
}

func (p *gitLabPublisher) publishSummary(ctx context.Context, rep *report.Report, out *Outcome) error {
	if !p.cfg.SummaryEnabled() {
		return nil
	}
	body := SummaryBody(rep)
	if p.cfg.DryRun {
		id, ok, err := p.st.SummaryNoteID(ctx, rep.ProjectPath, rep.MRIID)
		if err != nil {
			return fmt.Errorf("publish summary id: %w", err)
		}
		if ok {
			out.SummaryNoteID = id
		}
		return nil
	}
	id, ok, err := p.st.SummaryNoteID(ctx, rep.ProjectPath, rep.MRIID)
	if err != nil {
		return fmt.Errorf("publish summary id: %w", err)
	}
	if !ok || id == 0 {
		nid, err := p.cl.CreateMergeRequestNote(ctx, rep.ProjectPath, rep.MRIID, body)
		if err != nil {
			if isFatal(err, false) {
				return fmt.Errorf("publish summary create: %w", err)
			}
			out.Notes = appendUnique(out.Notes, err.Error())
			return nil
		}
		if err := p.st.SetSummaryNoteID(ctx, rep.ProjectPath, rep.MRIID, nid); err != nil {
			return fmt.Errorf("publish summary store: %w", err)
		}
		out.SummaryNoteID = nid
		return nil
	}
	if err := p.cl.UpdateMergeRequestNote(ctx, rep.ProjectPath, rep.MRIID, id, body); err != nil {
		if isFatal(err, false) {
			return fmt.Errorf("publish summary update: %w", err)
		}
		out.Notes = appendUnique(out.Notes, err.Error())
		return nil
	}
	out.SummaryNoteID = id
	return nil
}

func (p *gitLabPublisher) publishStatus(ctx context.Context, rep *report.Report, out *Outcome) error {
	if !p.cfg.CommitStatusEnabled() {
		return nil
	}
	state := commitStatusState(rep)
	out.CommitStatus = state
	if p.cfg.DryRun {
		return nil
	}
	sha := ""
	if rep != nil {
		sha = rep.Refs.HeadSHA
	}
	desc := commitStatusDescription(rep)
	if err := p.cl.SetCommitStatus(ctx, rep.ProjectPath, sha, state, "crev", desc); err != nil {
		if isFatal(err, false) {
			return fmt.Errorf("publish commit status: %w", err)
		}
		out.Notes = appendUnique(out.Notes, err.Error())
	}
	return nil
}
