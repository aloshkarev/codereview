package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestMypyParsesFixture(t *testing.T) {
	got := parseOrFatal(t, Mypy, fixture(t, "mypy.json"), nil)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"mypy", "assignment", "pkg/app.py",
		"Incompatible types in assignment (expression has type \"str\", variable has type \"int\")",
		14, 0, model.SeverityMajor,
	))
	assertFinding(t, got[1], wantFinding(
		"mypy", "import-untyped", "pkg/util.py",
		"Library stubs not installed for \"requests\"",
		3, 0, model.SeverityMajor,
	))
	assertFinding(t, got[2], wantFinding(
		"mypy", "note", "pkg/util.py",
		"Revealed type is \"builtins.str\"",
		20, 0, model.SeverityInfo,
	))
}

func TestMypySkipsUnparseableLine(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("not-json\n" + string(fixture(t, "mypy.json")))
	got := parseOrFatal(t, Mypy, in, nil)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if !strings.Contains(logBuf.String(), "mypy") {
		t.Errorf("debug log %q: want mypy format name", logBuf.String())
	}
}
