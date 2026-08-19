package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/model"
)

func TestDecideFirstRunPostsAll(t *testing.T) {
	st := openTemp(t)
	a := finding("r1", "a.go", "x = 1", 4, model.SeverityMajor)
	b := finding("r2", "b.go", "y = 2", 8, model.SeverityMinor)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "p",
		MRIID:       1,
		HeadSHA:     "h1",
		Findings:    []model.Finding{a, b},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 2 {
		t.Fatalf("decisions = %d, want 2", len(decs))
	}
	for _, d := range decs {
		if d.Action != ActionPost {
			t.Errorf("fingerprint %s: action = %s, want post", d.Finding.Fingerprint, d.Action)
		}
	}
}

func TestDecideSecondIdenticalRunSkipsAll(t *testing.T) {
	st := openTemp(t)
	a := finding("r1", "a.go", "x = 1", 4, model.SeverityMajor)
	in := DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}}
	first, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	in.HeadSHA = "h2"
	second, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].Action != ActionPost {
		t.Fatalf("first = %+v, want post", first)
	}
	if len(second) != 1 || second[0].Action != ActionSkip {
		t.Fatalf("second = %+v, want skip", second)
	}
}

func TestDecideAbsentFindingResolves(t *testing.T) {
	st := openTemp(t)
	a := finding("r1", "a.go", "x = 1", 4, model.SeverityMajor)
	b := finding("r2", "b.go", "y = 2", 8, model.SeverityMinor)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a, b}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(b, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "p",
		MRIID:       1,
		HeadSHA:     "h2",
		Findings:    []model.Finding{a},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawSkip, sawResolve bool
	for _, d := range decs {
		switch d.Action {
		case ActionSkip:
			if d.Finding.Fingerprint != a.Fingerprint {
				t.Errorf("skip for unexpected %s", d.Finding.Fingerprint)
			}
			sawSkip = true
		case ActionResolve:
			if d.Previous.Fingerprint != b.Fingerprint {
				t.Errorf("resolve previous = %s, want b", d.Previous.Fingerprint)
			}
			if d.Previous.DiscussionID == "" {
				t.Error("resolve must carry discussion id for T19")
			}
			sawResolve = true
		default:
			t.Errorf("unexpected action %s", d.Action)
		}
	}
	if !sawSkip || !sawResolve {
		t.Fatalf("skip=%v resolve=%v in %+v", sawSkip, sawResolve, actionsOf(decs))
	}
	if err := st.ConfirmResolved(ctx(), "p", 1, b.Fingerprint); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "p", 1, b.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("resolved row missing: ok=%v err=%v", ok, err)
	}
	if got.Status != StatusResolved {
		t.Errorf("status = %s, want resolved", got.Status)
	}
}

func TestDecideLineMovedSameFingerprintUpdates(t *testing.T) {
	st := openTemp(t)
	code := "if err != nil { return err }"
	at10 := finding("nilerr", "f.go", code, 10, model.SeverityMajor)
	at40 := finding("nilerr", "f.go", code, 40, model.SeverityMajor)
	if at10.Fingerprint != at40.Fingerprint {
		t.Fatalf("precondition: fingerprints differ: %s vs %s", at10.Fingerprint, at40.Fingerprint)
	}
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{at10}}); err != nil {
		t.Fatal(err)
	}
	rec := published(at10, "p", 1, "h1")
	if err := st.RecordPublished(ctx(), rec); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "p",
		MRIID:       1,
		HeadSHA:     "h2",
		Findings:    []model.Finding{at40},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionUpdate {
		t.Fatalf("got %+v, want update", actionsOf(decs))
	}
	if decs[0].Previous.Line != 10 || decs[0].Finding.Line != 40 {
		t.Errorf("update previous.line=%d finding.line=%d", decs[0].Previous.Line, decs[0].Finding.Line)
	}
	if decs[0].Previous.DiscussionID != rec.DiscussionID {
		t.Error("update must carry the existing discussion id")
	}
}

func TestDecideClaimedWithoutConfirmReconcilesNotPost(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	first, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Action != ActionPost {
		t.Fatalf("first action = %s", first[0].Action)
	}
	second, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Action != ActionReconcile {
		t.Fatalf("after crash-before-confirm got %v, want reconcile", actionsOf(second))
	}
}

func TestDecideRecordOutOfOrderDoesNotDuplicate(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h0")); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionSkip {
		t.Fatalf("out-of-order record then decide got %v, want skip (not post)", actionsOf(decs))
	}
}

func TestDecideEmptyFingerprintRejected(t *testing.T) {
	st := openTemp(t)
	_, err := st.DecideAndClaim(ctx(), DecideInput{
		ProjectPath: "p",
		MRIID:       1,
		Findings:    []model.Finding{{RuleID: "r", Path: "a.go", Line: 1}},
	})
	if err == nil {
		t.Fatal("expected error for empty fingerprint")
	}
	if !strings.Contains(err.Error(), "fingerprint") {
		t.Errorf("error %q does not mention fingerprint", err)
	}
}

func TestDecideDryRunDoesNotWrite(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	decs, err := st.Decide(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionPost {
		t.Fatalf("dry-run decide = %v, want post", actionsOf(decs))
	}
	_, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("Decide (dry-run) wrote a claimed row")
	}
}

func TestDecideDismissedSkipsEvenIfPresent(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmDismissed(ctx(), "p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionSkip {
		t.Fatalf("dismissed present finding got %v, want skip", actionsOf(decs))
	}
}

func TestDecideResolvedThenReturnedUpdates(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmResolved(ctx(), "p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionUpdate {
		t.Fatalf("regression of resolved finding got %v, want update (reopen)", actionsOf(decs))
	}
}

func TestDecideClaimThenAbsentFindingReconciles(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	first, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Action != ActionPost {
		t.Fatalf("first action = %s", first[0].Action)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("claimed row missing: ok=%v err=%v", ok, err)
	}
	if got.ClaimedAt.IsZero() {
		t.Fatal("ClaimedAt must be exported so T19 can log how stale a reconcile is")
	}
	// Crash after a (possibly successful) GitLab post: no RecordPublished, finding gone.
	second, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 {
		t.Fatalf("decisions = %d, want 1", len(second))
	}
	d := second[0]
	if d.Action != ActionReconcile {
		t.Fatalf("action = %s, want reconcile so T19 searches FingerprintMarker", d.Action)
	}
	if d.Finding.Fingerprint != "" {
		t.Errorf("Finding must be zero for an absent fingerprint, got %s", d.Finding.Fingerprint)
	}
	if d.Previous.Status != StatusClaimed {
		t.Errorf("Previous.Status = %s, want claimed", d.Previous.Status)
	}
	if d.Previous.DiscussionID != "" || d.Previous.NoteID != 0 {
		t.Errorf("ids discussion=%q note=%d, want empty", d.Previous.DiscussionID, d.Previous.NoteID)
	}
	if d.Previous.ClaimedAt.IsZero() {
		t.Error("Previous.ClaimedAt must be set")
	}
}

func TestRecordPublishedRejectsEmptyGitLabIDs(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}}); err != nil {
		t.Fatal(err)
	}
	bad := published(a, "p", 1, "h1")
	bad.DiscussionID = ""
	bad.NoteID = 0
	err := st.RecordPublished(ctx(), bad)
	if err == nil {
		t.Fatal("expected error for empty GitLab ids")
	}
	if !errors.Is(err, ErrEmptyGitLabIDs) {
		t.Errorf("error = %v, want ErrEmptyGitLabIDs", err)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("row missing after rejected record: ok=%v err=%v", ok, err)
	}
	if got.Status != StatusClaimed {
		t.Errorf("status = %s, want claimed", got.Status)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionReconcile {
		t.Fatalf("after empty-id record got %v, want reconcile (not skip)", actionsOf(decs))
	}
}

func TestRecordPublishedZeroValueIDsRejected(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	err := st.RecordPublished(ctx(), PublishedFinding{
		Fingerprint: a.Fingerprint,
		ProjectPath: "p",
		MRIID:       1,
	})
	if err == nil {
		t.Fatal("expected error for zero-value GitLab ids")
	}
	if !errors.Is(err, ErrEmptyGitLabIDs) {
		t.Errorf("error = %v, want ErrEmptyGitLabIDs", err)
	}
	_, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("rejected record must not insert a published row")
	}
}

func TestDecideDisappearAndReturnTwice(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 10, model.SeverityInfo)
	rec := published(a, "p", 1, "h1")
	if err := st.RecordPublished(ctx(), rec); err != nil {
		t.Fatal(err)
	}
	in := DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2"}
	gone, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0].Action != ActionResolve {
		t.Fatalf("first disappear got %v, want resolve", actionsOf(gone))
	}
	if err := st.ConfirmResolved(ctx(), "p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	in.Findings = []model.Finding{a}
	in.HeadSHA = "h3"
	back, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 1 || back[0].Action != ActionUpdate {
		t.Fatalf("first return got %v, want update", actionsOf(back))
	}
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h3")); err != nil {
		t.Fatal(err)
	}
	in.Findings = nil
	in.HeadSHA = "h4"
	gone2, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone2) != 1 || gone2[0].Action != ActionResolve {
		t.Fatalf("second disappear got %v, want resolve", actionsOf(gone2))
	}
	if err := st.ConfirmResolved(ctx(), "p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	in.Findings = []model.Finding{a}
	in.HeadSHA = "h5"
	back2, err := st.DecideAndClaim(ctx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(back2) != 1 || back2[0].Action != ActionUpdate {
		t.Fatalf("second return got %v, want update", actionsOf(back2))
	}
}

func TestDecideTwoFindingsSwapLinesBothUpdate(t *testing.T) {
	st := openTemp(t)
	a10 := finding("r1", "a.go", "aaa", 10, model.SeverityInfo)
	b20 := finding("r2", "a.go", "bbb", 20, model.SeverityMinor)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a10, b20}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(a10, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	recB := published(b20, "p", 1, "h1")
	recB.DiscussionID = "d2"
	recB.NoteID = 22
	if err := st.RecordPublished(ctx(), recB); err != nil {
		t.Fatal(err)
	}
	a20 := finding("r1", "a.go", "aaa", 20, model.SeverityInfo)
	b10 := finding("r2", "a.go", "bbb", 10, model.SeverityMinor)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a20, b10}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 2 {
		t.Fatalf("decisions = %d, want 2", len(decs))
	}
	for _, d := range decs {
		if d.Action != ActionUpdate {
			t.Errorf("fingerprint %s: action = %s, want update", d.Finding.Fingerprint, d.Action)
		}
	}
}

func TestDecideHeadSHAChangeBetweenClaimAndConfirm(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h2")); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("row missing: ok=%v err=%v", ok, err)
	}
	if got.HeadSHA != "h2" {
		t.Errorf("HeadSHA = %q, want h2 (confirm SHA wins)", got.HeadSHA)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionSkip {
		t.Fatalf("after confirm with new SHA got %v, want skip", actionsOf(decs))
	}
}

func actionsOf(decs []Decision) []Action {
	out := make([]Action, len(decs))
	for i, d := range decs {
		out[i] = d.Action
	}
	return out
}

func forceTombstone(t *testing.T, st *Store, project string, iid int) {
	t.Helper()
	if err := st.MarkClosed(ctx(), project, iid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx(), `UPDATE merge_requests SET closed_at = 1 WHERE project_path = ? AND mr_iid = ?`, project, iid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneOlderThan(ctx(), time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
}

func TestDecideAfterStaleOpenPruneReconcilesInsteadOfPost(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)

	dry, err := st.Decide(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry) != 1 || dry[0].Action != ActionReconcile || !dry[0].RecoverOnly {
		t.Fatalf("dry-run after prune = %v recoverOnly=%v, want reconcile recover-only", actionsOf(dry), len(dry) == 1 && dry[0].RecoverOnly)
	}
	if _, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint); err != nil || ok {
		t.Fatalf("dry-run wrote a row: ok=%v err=%v", ok, err)
	}

	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionReconcile || !decs[0].RecoverOnly {
		t.Fatalf("after prune = %v recoverOnly=%v, want reconcile recover-only (not post)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
	if decs[0].Finding.Fingerprint != a.Fingerprint {
		t.Fatal("Finding must be present so T19 searches; a miss must not post")
	}
	if decs[0].Previous.Status != StatusClaimed {
		t.Errorf("Previous.Status = %s, want claimed (claim-before-GitLab)", decs[0].Previous.Status)
	}
	if decs[0].Previous.DiscussionID != "" || decs[0].Previous.NoteID != 0 {
		t.Errorf("claimed prune-reconcile must have empty GitLab ids: %+v", decs[0].Previous)
	}
	got, ok, err := st.AlreadyPublished(ctx(), "p", 1, a.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("claim row missing: ok=%v err=%v", ok, err)
	}
	if got.Status != StatusClaimed {
		t.Errorf("stored status = %s, want claimed", got.Status)
	}
}

func TestDecideAfterPruneRecordedFindingSkips(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	if _, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h2")); err != nil {
		t.Fatal(err)
	}
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h3", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionSkip {
		t.Fatalf("rehydrated finding = %v, want skip", actionsOf(decs))
	}
}

func TestDecideTombstoneRecoverOnlySurvivesSecondClaim(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	first, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].Action != ActionReconcile || !first[0].RecoverOnly {
		t.Fatalf("first claim = %v recoverOnly=%v, want reconcile recover-only", actionsOf(first), len(first) == 1 && first[0].RecoverOnly)
	}
	second, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h3", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Action != ActionReconcile || !second[0].RecoverOnly {
		t.Fatalf("second claim over claimed row = %v recoverOnly=%v, want recover-only still set", actionsOf(second), len(second) == 1 && second[0].RecoverOnly)
	}
}

func TestDecideClaimThenTombstoneIsCrashReconcile(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	first, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h1", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].Action != ActionPost {
		t.Fatalf("pre-prune claim = %v, want post", actionsOf(first))
	}
	forceTombstone(t, st, "p", 1)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionReconcile || decs[0].RecoverOnly {
		t.Fatalf("claim-then-tombstone = %v recoverOnly=%v, want crash reconcile (miss may post)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
}

func TestDecideNewFindingOnPruneTombstonePosts(t *testing.T) {
	st := openTemp(t)
	old := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(old, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	fresh := finding("r2", "b.go", "y", 2, model.SeverityMinor)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionPost || decs[0].RecoverOnly {
		t.Fatalf("new finding on tombstone = %v recoverOnly=%v, want post (never published)", actionsOf(decs), len(decs) == 1 && decs[0].RecoverOnly)
	}
}

func TestDecideTombstoneOmitsAbsentFingerprints(t *testing.T) {
	st := openTemp(t)
	old := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(old, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 0 {
		t.Fatalf("empty report after tombstone = %v, want no absent-finding reconcile", actionsOf(decs))
	}
}

func TestDecideDismissedSurvivesClosedTombstone(t *testing.T) {
	st := openTemp(t)
	a := finding("r", "a.go", "x", 1, model.SeverityInfo)
	if err := st.RecordPublished(ctx(), published(a, "p", 1, "h1")); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmDismissed(ctx(), "p", 1, a.Fingerprint); err != nil {
		t.Fatal(err)
	}
	forceTombstone(t, st, "p", 1)
	shifted := a
	shifted.Line = 40
	decs, err := st.DecideAndClaim(ctx(), DecideInput{ProjectPath: "p", MRIID: 1, HeadSHA: "h2", Findings: []model.Finding{shifted}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decs) != 1 || decs[0].Action != ActionSkip {
		t.Fatalf("dismissed after tombstone = %v, want skip", actionsOf(decs))
	}
}
