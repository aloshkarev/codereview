package model

import (
	"strings"
	"testing"
)

func TestParseSeverityAcceptsValidValuesCaseInsensitively(t *testing.T) {
	cases := []struct {
		in   string
		want Severity
	}{
		{"info", SeverityInfo},
		{"INFO", SeverityInfo},
		{"Info", SeverityInfo},
		{"minor", SeverityMinor},
		{"MINOR", SeverityMinor},
		{"major", SeverityMajor},
		{"MaJoR", SeverityMajor},
		{"critical", SeverityCritical},
		{"CRITICAL", SeverityCritical},
		{"blocker", SeverityBlocker},
		{"Blocker", SeverityBlocker},
	}
	for _, tc := range cases {
		got, err := ParseSeverity(tc.in)
		if err != nil {
			t.Errorf("ParseSeverity(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseSeverity(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseSeverityRejectsUnknownValues(t *testing.T) {
	for _, in := range []string{"", "warning", "fatal", "high", " info", "info "} {
		got, err := ParseSeverity(in)
		if err == nil {
			t.Errorf("ParseSeverity(%q) = %q, want error", in, got)
		}
	}
}

func TestSeverityRankOrdersFiveLevels(t *testing.T) {
	order := []Severity{
		SeverityInfo,
		SeverityMinor,
		SeverityMajor,
		SeverityCritical,
		SeverityBlocker,
	}
	for i := 0; i < len(order)-1; i++ {
		if order[i].Rank() >= order[i+1].Rank() {
			t.Errorf("Rank(%s)=%d is not less than Rank(%s)=%d",
				order[i], order[i].Rank(), order[i+1], order[i+1].Rank())
		}
	}
}

func TestSeverityValid(t *testing.T) {
	for _, s := range []Severity{
		SeverityInfo, SeverityMinor, SeverityMajor, SeverityCritical, SeverityBlocker,
	} {
		if !s.Valid() {
			t.Errorf("%q.Valid() = false, want true", s)
		}
	}
	if Severity("INFO").Valid() {
		t.Error(`Severity("INFO").Valid() = true, want false: Valid checks canonical values, not case-folded input`)
	}
	if Severity("").Valid() {
		t.Error(`Severity("").Valid() = true, want false`)
	}
}

func TestParseSeverityErrorNamesInput(t *testing.T) {
	_, err := ParseSeverity("banana")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "banana") {
		t.Errorf("error %q does not name the rejected input", err)
	}
}
