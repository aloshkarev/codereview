package publish

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"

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

// publishRun tracks which findings landed inline so the summary can list
// every finding that did not. landed fingerprints have a live discussion
// that still represents them; reasons explain misses.
type publishRun struct {
	landed            map[string]struct{}
	reasons           map[string]string
	discussions       []*gogitlab.Discussion
	discussionsLoaded bool
}

func newPublishRun() *publishRun {
	return &publishRun{
		landed:  make(map[string]struct{}),
		reasons: make(map[string]string),
	}
}

func (r *publishRun) markLanded(fp string) {
	if r == nil || fp == "" {
		return
	}
	r.landed[fp] = struct{}{}
}

func (r *publishRun) miss(f model.Finding, reason string) {
	if r == nil || f.Fingerprint == "" {
		return
	}
	if reason == "" {
		reason = "not posted inline"
	}
	r.reasons[f.Fingerprint] = reason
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

	run := newPublishRun()
	// Always run decide so gone findings can be resolved even when
	// inline: false. post/update are no-ops unless inline is on and the
	// finding is still inline-intended.
	if err := p.publishInline(ctx, rep, &out, run); err != nil {
		out.Notes = appendUnique(out.Notes, err.Error())
		_ = p.publishSummary(ctx, rep, &out, run)
		_ = p.publishStatus(ctx, rep, &out)
		return out, err
	}

	if err := p.publishSummary(ctx, rep, &out, run); err != nil {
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

func (p *gitLabPublisher) publishInline(ctx context.Context, rep *report.Report, out *Outcome, run *publishRun) error {
	stored, err := p.st.PublishedFor(ctx, rep.ProjectPath, rep.MRIID)
	if err != nil {
		return fmt.Errorf("publish decide load: %w", err)
	}
	in := store.DecideInput{
		ProjectPath: rep.ProjectPath,
		MRIID:       rep.MRIID,
		HeadSHA:     rep.Refs.HeadSHA,
		Findings:    decideFindings(rep, stored, p.cfg.InlineEnabled()),
	}
	var decs []store.Decision
	if p.cfg.DryRun {
		decs, err = p.st.Decide(ctx, in)
	} else {
		decs, err = p.st.DecideAndClaim(ctx, in)
	}
	if err != nil {
		return fmt.Errorf("publish decide: %w", err)
	}
	for _, d := range decs {
		if err := p.handleDecision(ctx, rep, d, out, run); err != nil {
			return err
		}
	}
	return nil
}

// decideFindings feeds the store every fingerprint that must not look
// absent: currently inline-intended findings (when inline is on) and any
// finding that already has a stored row (so demotion cannot resolve a live
// defect). New findings that will only appear in the summary are omitted
// so they are not claimed.
func decideFindings(rep *report.Report, stored []store.PublishedFinding, inlineOn bool) []model.Finding {
	have := make(map[string]struct{}, len(stored))
	for _, p := range stored {
		have[p.Fingerprint] = struct{}{}
	}
	if rep == nil {
		return nil
	}
	out := make([]model.Finding, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		if _, known := have[f.Fingerprint]; known {
			out = append(out, f)
			continue
		}
		if inlineOn && inlineIntended(f) {
			out = append(out, f)
		}
	}
	return out
}

func (p *gitLabPublisher) handleDecision(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome, run *publishRun) error {
	switch d.Action {
	case store.ActionPost:
		return p.handlePost(ctx, rep, d, out, run)
	case store.ActionUpdate:
		return p.handleUpdate(ctx, rep, d, out, run)
	case store.ActionSkip:
		p.handleSkip(d, out, run)
		return nil
	case store.ActionResolve:
		return p.handleResolve(ctx, rep, d, out)
	case store.ActionReconcile:
		return p.handleReconcile(ctx, rep, d, out, run)
	default:
		return fmt.Errorf("publish: unhandled action %q", d.Action)
	}
}

func (p *gitLabPublisher) canPlaceInline(f model.Finding) bool {
	return p.cfg.InlineEnabled() && inlineIntended(f)
}

func (p *gitLabPublisher) skipPlacement(f model.Finding, out *Outcome, run *publishRun) {
	out.InlineSkipped++
	reason := "not eligible for inline placement"
	if !p.cfg.InlineEnabled() {
		reason = "inline commenting disabled"
	}
	run.miss(f, reason)
	p.log.Debug("publish inline skip", "fingerprint", f.Fingerprint, "reason", reason)
}

func (p *gitLabPublisher) handleSkip(d store.Decision, out *Outcome, run *publishRun) {
	out.InlineSkipped++
	f := d.Finding
	if f.Fingerprint == "" {
		return
	}
	// An existing discussion still represents this finding only while it
	// remains inline-intended. Demotion is a placement miss, not a skip
	// of a live thread.
	if inlineIntended(f) && d.Previous.DiscussionID != "" {
		run.markLanded(f.Fingerprint)
		return
	}
	reason := "not eligible for inline placement"
	if !p.cfg.InlineEnabled() {
		reason = "inline commenting disabled"
	}
	run.miss(f, reason)
}

func (p *gitLabPublisher) handlePost(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome, run *publishRun) error {
	if !p.canPlaceInline(d.Finding) {
		p.skipPlacement(d.Finding, out, run)
		return nil
	}
	if p.cfg.DryRun {
		out.InlineCreated++
		run.markLanded(d.Finding.Fingerprint)
		return nil
	}
	body := FindingBody(d.Finding)
	id, note, err := p.cl.CreateMergeRequestDiscussion(ctx, rep.ProjectPath, rep.MRIID, body, discussionPosition(rep, d.Finding))
	if err != nil {
		if isLineNotInDiff(err) {
			out.InlineSkipped++
			out.Notes = appendUnique(out.Notes, "inline skipped: line not in diff")
			run.miss(d.Finding, "line not in diff")
			p.log.Debug("publish inline skip", "fingerprint", d.Finding.Fingerprint, "reason", "line not in diff")
			return nil
		}
		if isFatal(err, false) {
			run.miss(d.Finding, "inline create failed")
			return fmt.Errorf("publish post: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		run.miss(d.Finding, "inline create failed")
		p.log.Debug("publish inline fail", "fingerprint", d.Finding.Fingerprint, "reason", "inline create failed")
		return nil
	}
	if err := p.record(ctx, rep, d.Finding, id, note); err != nil {
		run.miss(d.Finding, "inline create failed")
		return fmt.Errorf("publish post confirm: %w", err)
	}
	out.InlineCreated++
	run.markLanded(d.Finding.Fingerprint)
	return nil
}

func (p *gitLabPublisher) handleUpdate(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome, run *publishRun) error {
	if !p.canPlaceInline(d.Finding) {
		p.skipPlacement(d.Finding, out, run)
		return nil
	}
	if p.cfg.DryRun {
		out.InlineUpdated++
		run.markLanded(d.Finding.Fingerprint)
		return nil
	}
	body := FindingBody(d.Finding)
	var resolved *bool
	if d.Previous.Status == store.StatusResolved {
		unresolved := false
		resolved = &unresolved
	}
	err := p.cl.UpdateMergeRequestDiscussionNote(ctx, rep.ProjectPath, rep.MRIID, d.Previous.DiscussionID, d.Previous.NoteID, body, resolved)
	if err != nil {
		if isFatal(err, true) {
			run.miss(d.Finding, "inline update failed")
			return fmt.Errorf("publish update: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		run.miss(d.Finding, "inline update failed")
		p.log.Debug("publish inline fail", "fingerprint", d.Finding.Fingerprint, "reason", "inline update failed")
		return nil
	}
	if err := p.record(ctx, rep, d.Finding, d.Previous.DiscussionID, d.Previous.NoteID); err != nil {
		run.miss(d.Finding, "inline update failed")
		return fmt.Errorf("publish update confirm: %w", err)
	}
	out.InlineUpdated++
	run.markLanded(d.Finding.Fingerprint)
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

func (p *gitLabPublisher) mergeRequestDiscussions(ctx context.Context, rep *report.Report, run *publishRun) ([]*gogitlab.Discussion, error) {
	if run != nil && run.discussionsLoaded {
		return run.discussions, nil
	}
	list, err := p.cl.ListMergeRequestDiscussions(ctx, rep.ProjectPath, rep.MRIID)
	if err != nil {
		return nil, err
	}
	if run != nil {
		run.discussions = list
		run.discussionsLoaded = true
	}
	return list, nil
}

func (p *gitLabPublisher) handleReconcile(ctx context.Context, rep *report.Report, d store.Decision, out *Outcome, run *publishRun) error {
	fp := d.Previous.Fingerprint
	if fp == "" {
		fp = d.Finding.Fingerprint
	}
	present := d.Finding.Fingerprint != ""
	if p.cfg.DryRun {
		// Dry-run makes zero HTTP, so the marker cannot be searched.
		// Counting a present reconcile as create over-states what would
		// happen when the marker is already on the MR; update matches
		// the recovered-marker path.
		if present {
			if p.canPlaceInline(d.Finding) {
				out.InlineUpdated++
				run.markLanded(d.Finding.Fingerprint)
			} else {
				p.skipPlacement(d.Finding, out, run)
			}
		} else {
			out.InlineResolved++
		}
		return nil
	}
	list, err := p.mergeRequestDiscussions(ctx, rep, run)
	if err != nil {
		if isFatal(err, false) {
			if present {
				run.miss(d.Finding, "inline reconcile failed")
			}
			return fmt.Errorf("publish reconcile list: %w", err)
		}
		out.InlineFailed++
		out.Notes = appendUnique(out.Notes, err.Error())
		if present {
			run.miss(d.Finding, "inline reconcile failed")
		}
		return nil
	}
	hit, found := gitlab.FindDiscussionMarker(list, store.FingerprintMarker(fp))
	switch {
	case present && found:
		f := d.Finding
		if err := p.record(ctx, rep, f, hit.DiscussionID, hit.NoteID); err != nil {
			run.miss(f, "inline reconcile failed")
			return fmt.Errorf("publish reconcile confirm: %w", err)
		}
		if hit.Resolved {
			if err := p.st.ConfirmDismissed(ctx, rep.ProjectPath, rep.MRIID, f.Fingerprint); err != nil {
				run.miss(f, "inline reconcile failed")
				return fmt.Errorf("publish reconcile confirm dismissed: %w", err)
			}
			out.InlineSkipped++
			return nil
		}
		if p.canPlaceInline(f) {
			out.InlineUpdated++
			run.markLanded(f.Fingerprint)
		} else {
			p.skipPlacement(f, out, run)
		}
		return nil
	case present && !found:
		if d.RecoverOnly {
			if err := p.st.ConfirmDismissed(ctx, rep.ProjectPath, rep.MRIID, fp); err != nil {
				run.miss(d.Finding, "inline reconcile failed")
				return fmt.Errorf("publish reconcile confirm deleted: %w", err)
			}
			out.InlineSkipped++
			run.miss(d.Finding, "discussion deleted")
			return nil
		}
		return p.handlePost(ctx, rep, d, out, run)
	case !present && found:
		if err := p.cl.ResolveMergeRequestDiscussion(ctx, rep.ProjectPath, rep.MRIID, hit.DiscussionID, true); err != nil {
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

func (p *gitLabPublisher) placementMisses(rep *report.Report, run *publishRun) []PlacementMiss {
	if rep == nil {
		return nil
	}
	var out []PlacementMiss
	for _, f := range rep.Findings {
		if _, ok := run.landed[f.Fingerprint]; ok {
			continue
		}
		reason := run.reasons[f.Fingerprint]
		if reason == "" {
			switch {
			case !inlineIntended(f):
				reason = "not eligible for inline placement"
			case !p.cfg.InlineEnabled():
				reason = "inline commenting disabled"
			default:
				reason = "not posted inline"
			}
		}
		out = append(out, PlacementMiss{Finding: f, Reason: reason})
	}
	return out
}

func (p *gitLabPublisher) publishSummary(ctx context.Context, rep *report.Report, out *Outcome, run *publishRun) error {
	if !p.cfg.SummaryEnabled() {
		return nil
	}
	body := SummaryBody(rep, p.placementMisses(rep, run))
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
