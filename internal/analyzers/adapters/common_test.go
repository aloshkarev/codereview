package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

func TestSlugRuleID(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"printf: fmt.Printf format %s has arg n of wrong type int", "printf-fmt-printf-format-s-has-arg-n-of-wrong-type-int"},
		{"Hello, World!!", "hello-world"},
		{"!!! ???", "unknown"},
		{"---", "unknown"},
		{"copylocks: range copies lock value: github.com/demo/pkg.Counter contains sync.Mutex", "copylocks-range-copies-lock-value-github-com-demo-pkg-counte"},
		{"a", "a"},
		{"12abc", "12abc"},
	}
	for _, tc := range cases {
		got := slugRuleID(tc.in)
		if got != tc.want {
			t.Errorf("slugRuleID(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got == "" {
			t.Errorf("slugRuleID(%q) is empty", tc.in)
		}
	}
}

func TestTruncateTitle(t *testing.T) {
	short := "short message"
	if got := truncateTitle(short); got != short {
		t.Errorf("truncateTitle(short) = %q, want %q", got, short)
	}
	long := strings.Repeat("α", 125)
	got := truncateTitle(long)
	if got != strings.Repeat("α", 120) {
		t.Errorf("truncateTitle(long runes) len=%d, want 120 runes, got %q", len([]rune(got)), got)
	}
	if strings.Contains(got, "...") {
		t.Error("truncateTitle inserted an ellipsis")
	}
}

func TestRelativizePath(t *testing.T) {
	root := "/tmp/crev-repo"
	cases := []struct {
		in, want string
		drop     bool
	}{
		{"src/app.py", "src/app.py", false},
		{"./src/app.py", "src/app.py", false},
		{"/tmp/crev-repo/src/app.py", "src/app.py", false},
		{"/tmp/crev-repo/./src/app.py", "src/app.py", false},
		{"/usr/include/stdio.h", "", true},
		{"/tmp/crev-repo/../other/x.go", "", true},
		{"../outside.go", "../outside.go", false},
	}
	for _, tc := range cases {
		got, ok := relativizePath(tc.in, root)
		if tc.drop {
			if ok {
				t.Errorf("relativizePath(%q) kept %q, want drop", tc.in, got)
			}
			continue
		}
		if !ok {
			t.Errorf("relativizePath(%q) dropped, want %q", tc.in, tc.want)
			continue
		}
		if got != tc.want {
			t.Errorf("relativizePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAnalyzerFindingNoLineAnnotatesDescription(t *testing.T) {
	f, ok := analyzerFinding("go-vet", "printf", "pkg/a.go", "printf: bad format", 0, 0, model.SeverityMinor, analyzers.Request{RepoRoot: "/tmp/crev-repo"})
	if !ok {
		t.Fatal("finding was dropped")
	}
	if f.Line != 1 {
		t.Errorf("Line = %d, want 1", f.Line)
	}
	if f.EndLine != 0 {
		t.Errorf("EndLine = %d, want 0", f.EndLine)
	}
	if !strings.Contains(f.Description, "the tool reported no line") {
		t.Errorf("Description = %q, want a no-line note", f.Description)
	}
	if f.Title != "printf: bad format" {
		t.Errorf("Title = %q, want original message", f.Title)
	}
	wantFP := model.ComputeFingerprint("go-vet.printf", "pkg/a.go", "printf: bad format")
	if f.Fingerprint != wantFP {
		t.Errorf("Fingerprint used annotated description instead of the message")
	}
}

func TestAnalyzerFindingDropsPathOutsideRepo(t *testing.T) {
	logBuf := captureLog(t)
	_, ok := analyzerFinding("cppcheck", "nullPointer", "/usr/include/stdio.h", "Null pointer dereference", 10, 0, model.SeverityMajor, analyzers.Request{RepoRoot: "/tmp/crev-repo"})
	if ok {
		t.Fatal("finding outside repo root was kept")
	}
	if !strings.Contains(logBuf.String(), "stdio.h") {
		t.Errorf("debug log %q: want dropped path", logBuf.String())
	}
}
