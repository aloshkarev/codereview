package sarif

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	p := filepath.Join(filepath.Dir(file), "..", "..", "..", "test", "testdata", "analyzers", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestDecodeAndDiagnosticsFromSemgrepFixture(t *testing.T) {
	doc, err := Decode(fixture(t, "semgrep.sarif"))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if doc.Version != "2.1.0" {
		t.Errorf("Version = %q, want 2.1.0", doc.Version)
	}
	diags, err := Diagnostics(doc)
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if len(diags) != 2 {
		t.Fatalf("len = %d, want 2", len(diags))
	}
	d0 := diags[0]
	if d0.Tool != "semgrep" {
		t.Errorf("Tool = %q, want semgrep", d0.Tool)
	}
	if d0.RuleID != "python.lang.security.audit.dangerous-subprocess-use.dangerous-subprocess-use" {
		t.Errorf("RuleID = %q", d0.RuleID)
	}
	if d0.Level != "error" {
		t.Errorf("Level = %q, want error", d0.Level)
	}
	if d0.Message != "Detected subprocess call with shell=True. This is dangerous." {
		t.Errorf("Message = %q", d0.Message)
	}
	if d0.Path != "src/app.py" {
		t.Errorf("Path = %q, want src/app.py", d0.Path)
	}
	if d0.Line != 12 || d0.EndLine != 12 {
		t.Errorf("Line/EndLine = %d/%d, want 12/12", d0.Line, d0.EndLine)
	}

	d1 := diags[1]
	if d1.Level != "warning" {
		t.Errorf("second result Level = %q, want warning (rule default; result omitted level)", d1.Level)
	}
	if d1.Path != "/tmp/crev-repo/src/db.py" {
		t.Errorf("Path = %q, want stripped file:// URI", d1.Path)
	}
	if d1.Line != 40 || d1.EndLine != 41 {
		t.Errorf("Line/EndLine = %d/%d, want 40/41", d1.Line, d1.EndLine)
	}
}

func TestDecodeMalformedReturnsSARIFError(t *testing.T) {
	_, err := Decode([]byte(`{"version":`))
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "sarif") {
		t.Errorf("error %q: want sarif", err.Error())
	}
}

func TestDiagnosticsResolvesRuleIndexAndFileURI(t *testing.T) {
	doc, err := Decode([]byte(`{
		"version": "2.1.0",
		"runs": [{
			"tool": {"driver": {"name": "semgrep", "rules": [
				{"id": "from-index", "defaultConfiguration": {"level": "note"}}
			]}},
			"results": [{
				"ruleIndex": 0,
				"message": {"text": "indexed rule"},
				"locations": [{
					"physicalLocation": {
						"artifactLocation": {"uri": "file:///tmp/crev-repo/src/%66oo.py"},
						"region": {"startLine": 3, "startColumn": 1}
					}
				}]
			}]
		}]
	}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	diags, err := Diagnostics(doc)
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if len(diags) != 1 {
		t.Fatalf("len = %d, want 1", len(diags))
	}
	if diags[0].RuleID != "from-index" {
		t.Errorf("RuleID = %q, want from-index", diags[0].RuleID)
	}
	if diags[0].Level != "note" {
		t.Errorf("Level = %q, want note from rule default", diags[0].Level)
	}
	if diags[0].Path != "/tmp/crev-repo/src/foo.py" {
		t.Errorf("Path = %q, want URL-decoded file URI", diags[0].Path)
	}
	if diags[0].EndLine != 0 {
		t.Errorf("EndLine = %d, want 0 when omitted", diags[0].EndLine)
	}
}

func TestDiagnosticsDefaultsLevelToWarning(t *testing.T) {
	doc, err := Decode([]byte(`{
		"version": "2.1.0",
		"runs": [{
			"tool": {"driver": {"name": "semgrep", "rules": [{"id": "r1"}]}},
			"results": [{
				"ruleId": "r1",
				"message": {"text": "no level anywhere"},
				"locations": [{
					"physicalLocation": {
						"artifactLocation": {"uri": "a.py"},
						"region": {"startLine": 1}
					}
				}]
			}]
		}]
	}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	diags, err := Diagnostics(doc)
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if diags[0].Level != "warning" {
		t.Errorf("Level = %q, want warning default", diags[0].Level)
	}
}
