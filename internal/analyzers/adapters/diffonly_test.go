package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestFormatDiffClangFormatFixture(t *testing.T) {
	got := parseOrFatal(t, FormatDiff("clang-format"), fixture(t, "clang-format.diff"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"clang-format", "format", "src/foo.c",
		formatDiffMessage,
		1, 0, model.SeverityInfo,
	))
	wantSug0 := "@@ -1,3 +1,3 @@\n int main(void) {\n-    return 0;\n+  return 0;\n }"
	if got[0].Suggestion != wantSug0 {
		t.Errorf("Suggestion[0] =\n%q\nwant\n%q", got[0].Suggestion, wantSug0)
	}
	assertFinding(t, got[1], wantFinding(
		"clang-format", "format", "src/bar.c",
		formatDiffMessage,
		5, 0, model.SeverityInfo,
	))
	wantSug1 := "@@ -5,4 +5,4 @@ void g(void) {\n void g(void) {\n-    int x=1;\n+    int x = 1;\n }"
	if got[1].Suggestion != wantSug1 {
		t.Errorf("Suggestion[1] =\n%q\nwant\n%q", got[1].Suggestion, wantSug1)
	}
}

func TestFormatDiffRustfmtFixture(t *testing.T) {
	got := parseOrFatal(t, FormatDiff("rustfmt"), fixture(t, "rustfmt.diff"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Tool != "rustfmt" || got[1].Tool != "rustfmt" {
		t.Errorf("Tool = %q, %q, want rustfmt", got[0].Tool, got[1].Tool)
	}
	assertFinding(t, got[0], wantFinding(
		"rustfmt", "format", "src/main.rs",
		formatDiffMessage,
		1, 0, model.SeverityInfo,
	))
	assertFinding(t, got[1], wantFinding(
		"rustfmt", "format", "src/lib.rs",
		formatDiffMessage,
		8, 0, model.SeverityInfo,
	))
}

func TestFormatDiffMalformedReturnsError(t *testing.T) {
	_, err := FormatDiff("clang-format")([]byte("diff --git a/a.c b/a.c\n--- a/a.c\n+++ b/a.c\n@@ not-a-hunk\n"), nil, testReq())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "format-diff") {
		t.Errorf("error %q: want format-diff", err.Error())
	}
}
