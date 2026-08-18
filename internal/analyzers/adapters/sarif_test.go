package adapters

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/analyzers"
	"gitlab.local/tools/codereview/internal/model"
)

func TestSARIFParsesFixture(t *testing.T) {
	parse, ok := Registry()["sarif"]
	if !ok {
		t.Fatal("Registry missing sarif")
	}
	got, err := parse(fixture(t, "semgrep.sarif"), nil, analyzers.Request{RepoRoot: "/tmp/crev-repo"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	assertFinding(t, got[0], wantFinding(
		"semgrep", "python.lang.security.audit.dangerous-subprocess-use.dangerous-subprocess-use", "src/app.py",
		"Detected subprocess call with shell=True. This is dangerous.",
		12, 12, model.SeverityMajor,
	))
	assertFinding(t, got[1], wantFinding(
		"semgrep", "python.lang.security.audit.formatted-sql-query.formatted-sql-query", "src/db.py",
		"Detected SQL query using string formatting.",
		40, 41, model.SeverityMinor,
	))
}

func TestSARIFDropsPathOutsideRepo(t *testing.T) {
	logBuf := captureLog(t)
	parse := Registry()["sarif"]
	in := []byte(`{
		"version": "2.1.0",
		"runs": [{
			"tool": {"driver": {"name": "semgrep", "rules": [{"id": "r1"}]}},
			"results": [{
				"ruleId": "r1",
				"level": "error",
				"message": {"text": "system header"},
				"locations": [{
					"physicalLocation": {
						"artifactLocation": {"uri": "file:///usr/include/stdio.h"},
						"region": {"startLine": 10, "startColumn": 1}
					}
				}]
			}, {
				"ruleId": "r1",
				"level": "warning",
				"message": {"text": "in repo"},
				"locations": [{
					"physicalLocation": {
						"artifactLocation": {"uri": "src/ok.py"},
						"region": {"startLine": 2}
					}
				}]
			}]
		}]
	}`)
	got, err := parse(in, nil, analyzers.Request{RepoRoot: "/tmp/crev-repo"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1 (outside-root dropped)", len(got))
	}
	if got[0].Path != "src/ok.py" {
		t.Errorf("Path = %q, want src/ok.py", got[0].Path)
	}
	if !strings.Contains(logBuf.String(), "stdio.h") {
		t.Errorf("debug log %q: want dropped path", logBuf.String())
	}
}

func TestSARIFMalformedReturnsError(t *testing.T) {
	_, err := Registry()["sarif"]([]byte(`{"version":`), nil, testReq())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "sarif") {
		t.Errorf("error %q: want sarif", err.Error())
	}
}
