package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestGolangCILintParsesFixture(t *testing.T) {
	got := parseOrFatal(t, GolangCILint, fixture(t, "golangci-lint.json"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"golangci-lint", "errcheck", "pkg/open.go",
		"Error return value of `os.Open` is not checked",
		18, 0, model.SeverityMinor,
	))
	assertFinding(t, got[1], wantFinding(
		"golangci-lint", "staticcheck", "cmd/main.go",
		"this value of `err` is never used (SA4006)",
		42, 0, model.SeverityMinor,
	))
}

func TestGolangCILintMalformedReturnsError(t *testing.T) {
	_, err := GolangCILint([]byte(`{"Issues":`), nil, testReq())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "golangci-lint") {
		t.Errorf("error %q: want golangci-lint", err.Error())
	}
}
