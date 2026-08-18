package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestGoVetParsesFixture(t *testing.T) {
	got := parseOrFatal(t, GoVet, fixture(t, "govet.txt"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"go-vet", "printf-fmt-printf-format-s-has-arg-n-of-wrong-type-int", "pkg/print.go",
		"printf: fmt.Printf format %s has arg n of wrong type int",
		18, 0, model.SeverityMinor,
	))
	assertFinding(t, got[1], wantFinding(
		"go-vet", "copylocks-range-copies-lock-value-github-com-demo-pkg-counte", "pkg/lock.go",
		"copylocks: range copies lock value: github.com/demo/pkg.Counter contains sync.Mutex",
		7, 0, model.SeverityMinor,
	))
}

func TestGoVetReadsStderrWhenStdoutEmpty(t *testing.T) {
	got := parseOrFatal(t, GoVet, nil, fixture(t, "govet.txt"))
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
}

func TestGoVetSkipsUnparseableLine(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte("this is not a vet diagnostic\npkg/print.go:18:5: printf: fmt.Printf format %s has arg n of wrong type int\n")
	got := parseOrFatal(t, GoVet, in, nil)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Path != "pkg/print.go" {
		t.Errorf("Path = %q, want pkg/print.go", got[0].Path)
	}
	if !strings.Contains(logBuf.String(), "govet") {
		t.Errorf("debug log %q: want govet format name", logBuf.String())
	}
}
