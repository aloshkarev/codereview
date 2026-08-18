package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestClippyParsesFixture(t *testing.T) {
	got := parseOrFatal(t, Clippy, fixture(t, "clippy.jsonl"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"clippy", "clippy::unwrap_used", "src/main.rs",
		"used `unwrap()` on an `Option` value",
		12, 12, model.SeverityMinor,
	))
	assertFinding(t, got[1], wantFinding(
		"clippy", "clippy::collapsible_if", "src/lib.rs",
		"this `if` statement can be collapsed",
		8, 11, model.SeverityMajor,
	))
}

func TestClippySkipsUnparseableLine(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("not-json\n" + string(fixture(t, "clippy.jsonl")))
	got := parseOrFatal(t, Clippy, in, nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (unparseable line skipped)", len(got))
	}
	if !strings.Contains(logBuf.String(), "clippy") {
		t.Errorf("debug log %q: want clippy format name", logBuf.String())
	}
}
