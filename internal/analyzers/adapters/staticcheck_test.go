package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestStaticcheckParsesFixture(t *testing.T) {
	got := parseOrFatal(t, Staticcheck, fixture(t, "staticcheck.json"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"staticcheck", "SA4006", "pkg/unused.go",
		"this value of err is never used",
		10, 10, model.SeverityMajor,
	))
	assertFinding(t, got[1], wantFinding(
		"staticcheck", "S1000", "cmd/app.go",
		"should use for range instead of for { select {} }",
		24, 26, model.SeverityMinor,
	))
}

func TestStaticcheckSkipsUnparseableLine(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("not-json\n" + string(fixture(t, "staticcheck.json")))
	got := parseOrFatal(t, Staticcheck, in, nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if !strings.Contains(logBuf.String(), "staticcheck") {
		t.Errorf("debug log %q: want staticcheck format name", logBuf.String())
	}
}
