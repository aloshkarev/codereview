package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestRuffParsesFixture(t *testing.T) {
	got := parseOrFatal(t, Ruff, fixture(t, "ruff.json"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"ruff", "F401", "src/app.py",
		"`os` imported but unused",
		1, 1, model.SeverityMinor,
	))
	assertFinding(t, got[1], wantFinding(
		"ruff", "E501", "src/util.py",
		"Line too long (120 > 88 characters)",
		33, 33, model.SeverityMinor,
	))
}

func TestRuffMalformedReturnsError(t *testing.T) {
	_, err := Ruff([]byte(`{"code":`), nil, testReq())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "ruff") {
		t.Errorf("error %q: want ruff", err.Error())
	}
}
