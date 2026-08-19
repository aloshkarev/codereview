package report

import (
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func testFinding(rule, path, title string, sev model.Severity, line int) model.Finding {
	return model.Finding{
		RuleID:      rule,
		Path:        path,
		Title:       title,
		Description: title + " description",
		Severity:    sev,
		Line:        line,
		Fingerprint: model.ComputeFingerprint(rule, path, title),
	}
}

func TestMaxSeverityEmptyIsBelowInfo(t *testing.T) {
	r := &Report{}
	if got := r.MaxSeverity(); got != "" {
		t.Errorf("MaxSeverity() = %q, want empty (below info)", got)
	}
	if r.MaxSeverity().Rank() >= model.SeverityInfo.Rank() {
		t.Error("empty MaxSeverity must rank below info")
	}
	if r.ExceedsGate("info") {
		t.Error(`empty report ExceedsGate("info") = true, want false`)
	}
}

func TestExceedsGateEmptyReportIsBelowEveryGate(t *testing.T) {
	r := &Report{}
	for _, gate := range []string{"info", "minor", "major", "critical", "blocker", "none", ""} {
		if r.ExceedsGate(gate) {
			t.Errorf("empty ExceedsGate(%q) = true, want false", gate)
		}
	}
	infoOnly := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "info", model.SeverityInfo, 1),
	}}
	if !infoOnly.ExceedsGate("info") {
		t.Error("a real info finding must still meet the info gate")
	}
}

func TestMaxSeverityIsHighestRank(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "info", model.SeverityInfo, 1),
		testFinding("b", "b.go", "major", model.SeverityMajor, 1),
		testFinding("c", "c.go", "minor", model.SeverityMinor, 1),
	}}
	if got := r.MaxSeverity(); got != model.SeverityMajor {
		t.Errorf("MaxSeverity() = %q, want %q", got, model.SeverityMajor)
	}
}

func TestExceedsGateNoneAndEmptyAreFalse(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "blocker", model.SeverityBlocker, 1),
	}}
	if r.ExceedsGate("none") {
		t.Error(`ExceedsGate("none") = true, want false`)
	}
	if r.ExceedsGate("") {
		t.Error(`ExceedsGate("") = true, want false`)
	}
}

func TestExceedsGateComparesRanks(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "major", model.SeverityMajor, 1),
	}}
	if !r.ExceedsGate("major") {
		t.Error(`ExceedsGate("major") = false, want true: max rank equals the gate`)
	}
	if !r.ExceedsGate("minor") {
		t.Error(`ExceedsGate("minor") = false, want true: max rank is above the gate`)
	}
	if r.ExceedsGate("critical") {
		t.Error(`ExceedsGate("critical") = true, want false: max rank is below the gate`)
	}
}

func TestExceedsGateUnparseableIsFalse(t *testing.T) {
	r := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "blocker", model.SeverityBlocker, 1),
	}}
	if r.ExceedsGate("not-a-severity") {
		t.Error(`ExceedsGate("not-a-severity") = true, want false`)
	}
}

func TestFailsCommitStatusCleanDegradedAndThreshold(t *testing.T) {
	clean := &Report{}
	if clean.FailsCommitStatus("critical", true) {
		t.Error("clean report must not fail the commit status")
	}
	hot := &Report{Findings: []model.Finding{
		testFinding("a", "a.go", "blocker", model.SeverityBlocker, 1),
	}}
	if !hot.FailsCommitStatus("critical", false) {
		t.Error("blocker must fail fail_on=critical even when failOnDegraded is false")
	}
	degraded := &Report{Degraded: true}
	if !degraded.FailsCommitStatus("critical", true) {
		t.Error("degraded empty report must fail when failOnDegraded is true")
	}
	if degraded.FailsCommitStatus("critical", false) {
		t.Error("degraded empty report must not fail when failOnDegraded is false")
	}
	if degraded.ExceedsGate("critical") {
		t.Error("ExceedsGate must ignore Degraded")
	}
}
