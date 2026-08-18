package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestClangTidyParsesFixture(t *testing.T) {
	got := parseOrFatal(t, ClangTidy, fixture(t, "clang-tidy.txt"), nil)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"clang-tidy", "readability-identifier-naming", "src/session.cpp",
		"invalid case style for function 'StartSession'",
		12, 0, model.SeverityMinor,
	))
	assertFinding(t, got[1], wantFinding(
		"clang-tidy", "bugprone-use-after-move", "src/buffer.cpp",
		"'ptr' used after it was moved",
		40, 0, model.SeverityMajor,
	))
	assertFinding(t, got[2], wantFinding(
		"clang-tidy", "bugprone-use-after-move", "src/buffer.cpp",
		"move occurred here",
		38, 0, model.SeverityInfo,
	))
}

func TestClangTidySkipsUnparseableLine(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("totally-broken-line-with:colons:but-no-shape\nsrc/session.cpp:12:5: warning: invalid case style for function 'StartSession' [readability-identifier-naming]\n")
	got := parseOrFatal(t, ClangTidy, in, nil)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if !strings.Contains(logBuf.String(), "clang-tidy") {
		t.Errorf("debug log %q: want clang-tidy format name", logBuf.String())
	}
}
