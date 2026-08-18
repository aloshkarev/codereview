package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestClangTidyParsesFixture(t *testing.T) {
	got := parseOrFatal(t, ClangTidy, fixture(t, "clang-tidy.txt"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"clang-tidy", "readability-identifier-naming", "src/session.cpp",
		"invalid case style for function 'StartSession'",
		12, 0, model.SeverityMinor,
	))
	want1 := wantFinding(
		"clang-tidy", "bugprone-use-after-move", "src/buffer.cpp",
		"'ptr' used after it was moved",
		40, 0, model.SeverityMajor,
	)
	want1.Description = "'ptr' used after it was moved\nsrc/buffer.cpp:38: move occurred here"
	assertFinding(t, got[1], want1)
}

func TestClangTidySkipsOrphanNote(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("src/buffer.cpp:38:5: note: move occurred here [bugprone-use-after-move]\n")
	got := parseOrFatal(t, ClangTidy, in, nil)
	if len(got) != 0 {
		t.Fatalf("len = %d, want 0 (orphan note is not a finding)", len(got))
	}
	if !strings.Contains(logBuf.String(), "note") {
		t.Errorf("debug log %q: want skipped note", logBuf.String())
	}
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
