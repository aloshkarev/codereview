package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestCppcheckParsesFixture(t *testing.T) {
	got := parseOrFatal(t, Cppcheck, fixture(t, "cppcheck.xml"), nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	want0 := wantFinding(
		"cppcheck", "nullPointer", "src/session.c",
		"Null pointer dereference: p",
		18, 0, model.SeverityMajor,
	)
	want0.Title = "Null pointer dereference"
	want0.CWE = "476"
	assertFinding(t, got[0], want0)
	if got[0].CWE != "476" {
		t.Errorf("CWE = %q, want 476", got[0].CWE)
	}

	want1 := wantFinding(
		"cppcheck", "unreadVariable", "src/util.c",
		"Variable 'n' is assigned a value that is never used.",
		7, 0, model.SeverityInfo,
	)
	want1.CWE = "563"
	assertFinding(t, got[1], want1)
	if got[1].CWE != "563" {
		t.Errorf("CWE = %q, want 563", got[1].CWE)
	}
}

func TestCppcheckMalformedReturnsError(t *testing.T) {
	_, err := Cppcheck([]byte(`<errors><error id=`), nil, testReq())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "cppcheck") {
		t.Errorf("error %q: want cppcheck", err.Error())
	}
}

func TestCppcheckReadsStderrWhenStdoutEmpty(t *testing.T) {
	got := parseOrFatal(t, Cppcheck, nil, fixture(t, "cppcheck.xml"))
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
}

func TestCppcheckPrefersStderrOverProgressStdout(t *testing.T) {
	progress := []byte("Checking src/session.c ...\n1/2 files checked 50% done\nChecking src/util.c ...\n2/2 files checked 100% done\n")
	got := parseOrFatal(t, Cppcheck, progress, fixture(t, "cppcheck.xml"))
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	want0 := wantFinding(
		"cppcheck", "nullPointer", "src/session.c",
		"Null pointer dereference: p",
		18, 0, model.SeverityMajor,
	)
	want0.Title = "Null pointer dereference"
	want0.CWE = "476"
	assertFinding(t, got[0], want0)
	want1 := wantFinding(
		"cppcheck", "unreadVariable", "src/util.c",
		"Variable 'n' is assigned a value that is never used.",
		7, 0, model.SeverityInfo,
	)
	want1.CWE = "563"
	assertFinding(t, got[1], want1)
}

func TestCppcheckDropsErrorWithoutLocation(t *testing.T) {
	logBuf := captureLog(t)
	in := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<results version="2">
    <errors>
        <error id="missingIncludeSystem" severity="information" msg="Include file: &lt;stdio.h&gt; not found. Please note: This file does not exist." verbose="Include file: &lt;stdio.h&gt; not found. Please note: This file does not exist."/>
        <error id="nullPointer" severity="error" msg="Null pointer dereference" verbose="Null pointer dereference: p">
            <location file="src/session.c" line="18" column="5"/>
        </error>
    </errors>
</results>
`)
	got := parseOrFatal(t, Cppcheck, in, nil)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1 (location-less error dropped)", len(got))
	}
	if got[0].Path == "." {
		t.Fatal(`location-less <error> produced Path "."`)
	}
	if got[0].RuleID != "cppcheck.nullPointer" {
		t.Errorf("RuleID = %q, want cppcheck.nullPointer", got[0].RuleID)
	}
	if !strings.Contains(logBuf.String(), "missingIncludeSystem") {
		t.Errorf("debug log %q: want cppcheck id missingIncludeSystem", logBuf.String())
	}
}
