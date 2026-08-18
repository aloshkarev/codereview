package model

import (
	"strings"
	"testing"
	"unicode"
)

func TestNormalizeCodeCollapsesWhitespaceAndTrims(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"  x   =   1  ", "x = 1"},
		{"x\t=\n1", "x = 1"},
		{"\n\tx\n", "x"},
		{"   ", ""},
		{"", ""},
		{"a\r\nb", "a b"},
	}
	for _, tc := range cases {
		got := NormalizeCode(tc.in)
		if got != tc.want {
			t.Errorf("NormalizeCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeCodeLeavesStringLiteralsUntouched(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{`msg := "hello  world"`, `msg := "hello  world"`},
		{`s = 'hello  world'`, `s = 'hello  world'`},
		{`c := ' '`, `c := ' '`},
		{`s := "a\n  b"`, `s := "a\n  b"`},
		{`s := "say \"hello  there\""`, `s := "say \"hello  there\""`},
		{`c := '\''`, `c := '\''`},
		{`s := "keep\\  slash"`, `s := "keep\\  slash"`},
		{"x  =  \"a  b\"  +  y", `x = "a  b" + y`},
	}
	for _, tc := range cases {
		got := NormalizeCode(tc.in)
		if got != tc.want {
			t.Errorf("NormalizeCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestComputeFingerprintStableAndDistinct(t *testing.T) {
	a := ComputeFingerprint("rule.nilerr", "pkg/app.go", "if err != nil {\n\treturn err\n}")
	b := ComputeFingerprint("rule.nilerr", "pkg/app.go", "if err != nil {\n\treturn err\n}")
	if a != b {
		t.Fatalf("fingerprint not stable: %q vs %q", a, b)
	}

	if ComputeFingerprint("r1", "a.go", "x") == ComputeFingerprint("r2", "a.go", "x") {
		t.Error("fingerprint did not change when ruleID changed")
	}
	if ComputeFingerprint("r1", "a.go", "x") == ComputeFingerprint("r1", "b.go", "x") {
		t.Error("fingerprint did not change when path changed")
	}
	if ComputeFingerprint("r1", "a.go", "x") == ComputeFingerprint("r1", "a.go", "y") {
		t.Error("fingerprint did not change when code changed")
	}
}

func TestComputeFingerprintIndependentOfLineNumbers(t *testing.T) {
	// Line numbers are not inputs. The same rule, path and code at line 10
	// and line 40 must fingerprint identically so republishing is idempotent
	// when a hunk shifts.
	code := "if err != nil {\n\treturn err\n}"
	atLine10 := Finding{RuleID: "nilerr", Path: "f.go", Line: 10, Fingerprint: ComputeFingerprint("nilerr", "f.go", code)}
	atLine40 := Finding{RuleID: "nilerr", Path: "f.go", Line: 40, Fingerprint: ComputeFingerprint("nilerr", "f.go", code)}
	if atLine10.Fingerprint != atLine40.Fingerprint {
		t.Errorf("fingerprint depended on line number: %q vs %q", atLine10.Fingerprint, atLine40.Fingerprint)
	}
}

func TestComputeFingerprintIs64LowercaseHex(t *testing.T) {
	fp := ComputeFingerprint("r", "p.go", "x := 1")
	if len(fp) != 64 {
		t.Fatalf("len(fingerprint) = %d, want 64", len(fp))
	}
	if fp != strings.ToLower(fp) {
		t.Errorf("fingerprint is not lowercase: %q", fp)
	}
	for _, r := range fp {
		if !unicode.Is(unicode.ASCII_Hex_Digit, r) || (r >= 'A' && r <= 'F') {
			t.Fatalf("fingerprint contains %q, want lowercase hex", r)
		}
	}
}

func TestComputeFingerprintUsesNormalizedCode(t *testing.T) {
	a := ComputeFingerprint("r", "p.go", "x  =  1")
	b := ComputeFingerprint("r", "p.go", "x = 1")
	if a != b {
		t.Errorf("whitespace-equivalent code produced different fingerprints:\n%s\n%s", a, b)
	}
}
