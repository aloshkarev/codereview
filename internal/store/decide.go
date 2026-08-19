package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

// Action is the T19 publish step for one fingerprint. Honour every value;
// an unhandled case compiles and silently drops crash-recovery findings.
type Action string

const (
	// ActionPost: no stored row and the fingerprint is not a recorded
	// tombstone identity. T19 creates a GitLab discussion whose body
	// contains FingerprintMarker(Finding.Fingerprint), then RecordPublished
	// with the returned discussion and note ids. A first-seen fingerprint
	// on a tombstoned merge request still posts.
	ActionPost Action = "post"

	// ActionUpdate: stored row exists, fingerprint is still in the report, and
	// path/line/severity changed or status was resolved (regression). T19 PUTs
	// the note using Previous GitLab ids, then RecordPublished. Send
	// resolved=false only when Previous.Status is resolved (the finding
	// regressed). A line/path/severity change of a published row must not
	// unresolve a thread a human closed.
	ActionUpdate Action = "update"

	// ActionSkip: published and unchanged, or dismissed by a human. T19 must
	// not call GitLab.
	ActionSkip Action = "skip"

	// ActionResolve: stored row has GitLab ids and the fingerprint is absent.
	// T19 resolves the discussion using Previous.DiscussionID (do not delete),
	// then ConfirmResolved. Ids are already known; do not search the marker.
	ActionResolve Action = "resolve"

	// ActionReconcile: stored row is claimed (or otherwise has empty GitLab
	// ids), or Decision.RecoverOnly is set because this fingerprint was
	// published before a prune tombstone (published rows dropped after
	// GitLab confirmed the MR closed, plus max_age). T19 must not post
	// blindly. Search MR discussions once per Publish for
	// FingerprintMarker(Previous.Fingerprint, or Finding.Fingerprint when
	// Previous is empty), then:
	//
	//   - Finding present, RecoverOnly false (crash claim): marker found →
	//     RecordPublished, or ConfirmDismissed if the GitLab thread is
	//     already resolved; marker missing → treat as post (claim already
	//     held) and RecordPublished after create.
	//   - Finding present, RecoverOnly true (tombstone identity): marker
	//     found → same as crash hit; marker missing → do not post (a
	//     human may have deleted the thread). ConfirmDismissed so the
	//     next Decide skips.
	//   - Finding is the zero value (a stored claimed row whose finding
	//     disappeared): marker found → resolve that discussion then
	//     ConfirmResolved; marker missing → ConfirmResolved with no HTTP.
	//
	// RecoverOnly is derived from persistent store state, not from whether
	// this DecideAndClaim inserted the claimed row. A claimed row with
	// empty GitLab ids on a tombstone identity is still RecoverOnly after
	// a crash, a restart, or a second DecideAndClaim. Miss→post stays
	// only for a crash-shaped claim whose fingerprint was never recorded
	// as published (including a pre-prune ActionPost claim that prune
	// later tombstoned around).
	//
	// Tombstone reconcile applies only to fingerprints in the current
	// report. After prune there are no stored published rows, so
	// disappeared findings are not resolved from GitLab. Crash reconcile
	// of a claimed row still searches and resolves. Dismissed and resolved
	// rows survive prune and never take this path. A fingerprint that was
	// never published on this merge request is ActionPost even when
	// findings_pruned=1, once a v3 fingerprint list is present. A pre-v3
	// tombstone with no list is RecoverOnly for every missing fingerprint
	// until MarkOpen (episode flag cleared) or one DecideAndClaim records
	// the fingerprints it saw.
	//
	// This is the only action that recovers a comment posted then
	// unconfirmed when the store has no ids. A dedicated action would be
	// dropped by a switch that handles only post/update/skip/resolve.
	ActionReconcile Action = "reconcile"
)

// DecideInput is one pipeline run's findings for one merge request.
// Every Finding.Fingerprint must be non-empty; honesty renderer issues are
// not in Report.Findings and must not be passed in.
type DecideInput struct {
	ProjectPath string
	MRIID       int
	HeadSHA     string
	Findings    []model.Finding
}

// Decision is one fingerprint's publish action for T19.
// Finding is the current-report finding for post, update, skip, and reconcile
// while the finding is still present. Finding is the zero value when the
// fingerprint is absent (resolve, or reconcile of a claimed row whose finding
// disappeared). Previous is the stored row for update, skip, resolve, and
// reconcile.
// RecoverOnly is true when Action is reconcile because this fingerprint is
// a prune-tombstone identity (it was published, then the published row was
// dropped), not a crash claim. The bit is re-read from tombstone_fingerprints
// (or a legacy findings_pruned row whose fingerprint list was never recorded)
// on every Decide / DecideAndClaim, including a claimed-row retry after a
// crash. A pre-v3 tombstone stays RecoverOnly-all until MarkOpen or until
// one DecideAndClaim records the fingerprints it applied RecoverOnly to;
// later unknown fingerprints then post. T19 must not treat a missing marker
// as post: that is how a
// human-deleted discussion would be duplicated.
type Decision struct {
	Action      Action
	Finding     model.Finding
	Previous    PublishedFinding
	RecoverOnly bool
}

// FingerprintMarker returns the HTML comment T19 must embed in every created
// discussion body. After a crash, ActionReconcile recovers GitLab ids only by
// searching for this marker. Omitting it makes crash-after-post indistinguishable
// from crash-before-post except by posting a duplicate.
func FingerprintMarker(fp string) string {
	return "<!-- crev:fp=" + fp + " -->"
}

// Decide returns the same actions as DecideAndClaim without writing.
// Dry-run only. Production publishing must call DecideAndClaim.
func (s *Store) Decide(ctx context.Context, in DecideInput) ([]Decision, error) {
	return s.decide(ctx, in, false)
}

// DecideAndClaim plans actions and, in one BEGIN IMMEDIATE transaction, inserts
// status=claimed for every post and for every tombstone reconcile with empty
// Previous. Call this before any GitLab HTTP. Confirm after GitLab with
// RecordPublished or ConfirmResolved. A second call (or a call after a crash
// that claimed but never confirmed) re-derives RecoverOnly from persisted
// tombstone fingerprints; it must not turn a tombstone recovery into a post.
func (s *Store) DecideAndClaim(ctx context.Context, in DecideInput) ([]Decision, error) {
	return s.decide(ctx, in, true)
}

func (s *Store) decide(ctx context.Context, in DecideInput, claim bool) ([]Decision, error) {
	for i, f := range in.Findings {
		if f.Fingerprint == "" {
			return nil, fmt.Errorf("store: finding %d path %q: %w", i, f.Path, ErrEmptyFingerprint)
		}
	}
	if !claim {
		stored, err := s.PublishedFor(ctx, in.ProjectPath, in.MRIID)
		if err != nil {
			return nil, err
		}
		ts, err := s.loadTombstoneState(ctx, s.db, in.ProjectPath, in.MRIID)
		if err != nil {
			return nil, err
		}
		decs := planDecisions(in, stored, ts)
		s.warnLegacyTombstone(in, ts, decs)
		return decs, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: decide begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().Unix()
	if err := s.ensureMR(ctx, tx, in.ProjectPath, in.MRIID, now); err != nil {
		return nil, err
	}
	ts, err := s.loadTombstoneState(ctx, tx, in.ProjectPath, in.MRIID)
	if err != nil {
		return nil, err
	}
	stored, err := s.queryPublished(ctx, tx, `
SELECT `+publishedCols+` FROM published_findings
WHERE project_path = ? AND mr_iid = ?
ORDER BY fingerprint
`, in.ProjectPath, in.MRIID)
	if err != nil {
		return nil, fmt.Errorf("store: decide load: %w", err)
	}
	decs := planDecisions(in, stored, ts)
	s.warnLegacyTombstone(in, ts, decs)
	for i, d := range decs {
		if !claimNeeded(d) {
			continue
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO published_findings (
	project_path, mr_iid, fingerprint, discussion_id, note_id, path, line, severity,
	published_at, head_sha, status, claimed_at
) VALUES (?, ?, ?, '', 0, ?, ?, ?, 0, ?, ?, ?)
`, in.ProjectPath, in.MRIID, d.Finding.Fingerprint, d.Finding.Path, d.Finding.Line, string(d.Finding.Severity),
			in.HeadSHA, string(StatusClaimed), now)
		if err != nil {
			return nil, fmt.Errorf("store: claim %s: %w", d.Finding.Fingerprint, err)
		}
		if d.Action == ActionReconcile {
			decs[i].Previous = PublishedFinding{
				Fingerprint: d.Finding.Fingerprint,
				ProjectPath: in.ProjectPath,
				MRIID:       in.MRIID,
				Path:        d.Finding.Path,
				Line:        d.Finding.Line,
				Severity:    d.Finding.Severity,
				HeadSHA:     in.HeadSHA,
				Status:      StatusClaimed,
				ClaimedAt:   time.Unix(now, 0).UTC(),
			}
		}
	}
	if ts.legacyAll() {
		if err := recordLegacyTombstoneFingerprints(ctx, tx, in.ProjectPath, in.MRIID, decs); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: decide commit: %w", err)
	}
	return decs, nil
}

func (s *Store) warnLegacyTombstone(in DecideInput, ts tombstoneState, decs []Decision) {
	if !ts.legacyAll() {
		return
	}
	s.logger().Warn("legacy tombstone without fingerprint list; unknown fingerprints stay recover-only until this merge request is reopened or this DecideAndClaim records the fingerprints it saw",
		"project", in.ProjectPath, "mr_iid", in.MRIID, "recover_only", countRecoverOnly(decs))
}

func countRecoverOnly(decs []Decision) int {
	n := 0
	for _, d := range decs {
		if d.RecoverOnly {
			n++
		}
	}
	return n
}

func recordLegacyTombstoneFingerprints(ctx context.Context, tx *sql.Tx, project string, iid int, decs []Decision) error {
	n := 0
	for _, d := range decs {
		if !d.RecoverOnly {
			continue
		}
		fp := d.Finding.Fingerprint
		if fp == "" {
			fp = d.Previous.Fingerprint
		}
		if fp == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO tombstone_fingerprints (project_path, mr_iid, fingerprint)
VALUES (?, ?, ?)`, project, iid, fp); err != nil {
			return fmt.Errorf("store: record legacy tombstone fingerprint: %w", err)
		}
		n++
	}
	if n == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE merge_requests SET pruned_fingerprints_recorded = 1 WHERE project_path = ? AND mr_iid = ?
`, project, iid); err != nil {
		return fmt.Errorf("store: record legacy tombstone list: %w", err)
	}
	return nil
}

func claimNeeded(d Decision) bool {
	if d.Action == ActionPost {
		return true
	}
	return d.Action == ActionReconcile && d.Previous.Fingerprint == ""
}

func planDecisions(in DecideInput, stored []PublishedFinding, ts tombstoneState) []Decision {
	prev := make(map[string]PublishedFinding, len(stored))
	for _, p := range stored {
		prev[p.Fingerprint] = p
	}
	seen := make(map[string]struct{}, len(in.Findings))
	var out []Decision
	for _, f := range in.Findings {
		if _, dup := seen[f.Fingerprint]; dup {
			continue
		}
		seen[f.Fingerprint] = struct{}{}
		p, ok := prev[f.Fingerprint]
		if !ok {
			if ts.recoverOnly(f.Fingerprint) {
				out = append(out, Decision{Action: ActionReconcile, Finding: f, RecoverOnly: true})
				continue
			}
			out = append(out, Decision{Action: ActionPost, Finding: f})
			continue
		}
		d := Decision{Action: actionForExisting(f, p), Finding: f, Previous: p}
		if d.Action == ActionReconcile && p.DiscussionID == "" && p.NoteID == 0 {
			d.RecoverOnly = ts.recoverOnly(f.Fingerprint)
		}
		out = append(out, d)
	}
	var absent []PublishedFinding
	for fp, p := range prev {
		if _, ok := seen[fp]; ok {
			continue
		}
		if p.Status == StatusResolved || p.Status == StatusDismissed {
			continue
		}
		absent = append(absent, p)
	}
	sort.Slice(absent, func(i, j int) bool { return absent[i].Fingerprint < absent[j].Fingerprint })
	for _, p := range absent {
		out = append(out, Decision{Action: actionForAbsent(p), Previous: p})
	}
	return out
}

func actionForAbsent(p PublishedFinding) Action {
	if p.DiscussionID == "" || p.NoteID == 0 {
		return ActionReconcile
	}
	return ActionResolve
}

func actionForExisting(f model.Finding, p PublishedFinding) Action {
	switch p.Status {
	case StatusDismissed:
		return ActionSkip
	case StatusClaimed:
		if p.DiscussionID == "" && p.NoteID == 0 {
			return ActionReconcile
		}
		return ActionUpdate
	case StatusResolved:
		return ActionUpdate
	default:
		if p.Path != f.Path || p.Line != f.Line || p.Severity != f.Severity {
			return ActionUpdate
		}
		return ActionSkip
	}
}

// ConfirmResolved records that T19 resolved the GitLab discussion.
// Call this after GitLab resolve succeeds (or after reconcile of an absent
// claimed row found no marker, so there is nothing to resolve).
func (s *Store) ConfirmResolved(ctx context.Context, projectPath string, mrIID int, fingerprint string) error {
	return s.setStatus(ctx, projectPath, mrIID, fingerprint, StatusResolved)
}

// ConfirmDismissed records that a human resolved or dismissed the thread
// while the finding is still present. Subsequent Decide returns skip.
func (s *Store) ConfirmDismissed(ctx context.Context, projectPath string, mrIID int, fingerprint string) error {
	return s.setStatus(ctx, projectPath, mrIID, fingerprint, StatusDismissed)
}

func (s *Store) setStatus(ctx context.Context, projectPath string, mrIID int, fingerprint string, st Status) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE published_findings SET status = ? WHERE project_path = ? AND mr_iid = ? AND fingerprint = ?
`, string(st), projectPath, mrIID, fingerprint)
	if err != nil {
		return fmt.Errorf("store: set status %s: %w", st, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set status %s rows: %w", st, err)
	}
	if n == 0 {
		return fmt.Errorf("store: set status %s: unknown fingerprint %s", st, fingerprint)
	}
	return nil
}
