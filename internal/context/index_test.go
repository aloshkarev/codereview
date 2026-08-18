package context

import (
	gocontext "context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/lang"
)

// Four-language fixture: compute is defined in Go, called from that same
// file plus Rust and C, and mentioned only inside a Python comment/string.
const (
	fileComputeGo = "package demo\n\nfunc compute() int {\n\treturn 1\n}\n\nfunc localCall() int {\n\treturn compute()\n}\n"
	fileUseARS    = "fn use_a() {\n\tlet _ = compute();\n}\n\nfn wrap_a() {\n\tuse_a();\n}\n"
	fileUseBC     = "int use_b(void) {\n\treturn compute();\n}\n"
	fileNoisePy   = "# compute belongs only in this comment\ndef noise():\n    x = \"compute\"\n    return 0\n"
)

func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	return root
}

func testParser(t *testing.T) *lang.Parser {
	t.Helper()
	p := lang.NewParser()
	t.Cleanup(p.Close)
	return p
}

func buildTestIndex(t *testing.T, root string, opts IndexOptions) *Index {
	t.Helper()
	idx, err := BuildIndex(gocontext.Background(), root, testParser(t), opts)
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	if idx == nil {
		t.Fatal("BuildIndex returned nil Index")
	}
	return idx
}

func fixtureRepo(t *testing.T) string {
	t.Helper()
	return writeRepo(t, map[string]string{
		"compute.go": fileComputeGo,
		"use_a.rs":   fileUseARS,
		"use_b.c":    fileUseBC,
		"noise.py":   fileNoisePy,
	})
}

func TestDefinitionsOfFindsGoCompute(t *testing.T) {
	idx := buildTestIndex(t, fixtureRepo(t), IndexOptions{})
	got := idx.DefinitionsOf("compute")
	if len(got) != 1 {
		t.Fatalf("DefinitionsOf(compute) = %v, want exactly 1 definition", formatDefs(got))
	}
	d := got[0]
	if d.Name != "compute" || d.Path != "compute.go" || d.StartLine != 3 {
		t.Errorf("got name=%q path=%q start=%d, want compute compute.go:3", d.Name, d.Path, d.StartLine)
	}
	if d.Kind != lang.SymbolFunction {
		t.Errorf("kind = %q, want %q", d.Kind, lang.SymbolFunction)
	}
}

func TestReferencesToFindsCallSitesNotDefinition(t *testing.T) {
	idx := buildTestIndex(t, fixtureRepo(t), IndexOptions{})
	got := idx.ReferencesTo("compute")
	want := []Reference{
		{Path: "compute.go", Line: 8, Text: "\treturn compute()"},
		{Path: "use_a.rs", Line: 2, Text: "\tlet _ = compute();"},
		{Path: "use_b.c", Line: 2, Text: "\treturn compute();"},
	}
	assertRefs(t, got, want)

	for _, r := range got {
		if r.Path == "compute.go" && r.Line == 3 {
			t.Errorf("ReferencesTo reported the definition site itself: %+v", r)
		}
	}
}

func TestReferencesToSkipsCommentsAndStrings(t *testing.T) {
	idx := buildTestIndex(t, fixtureRepo(t), IndexOptions{})
	got := idx.ReferencesTo("compute")
	for _, r := range got {
		if r.Path == "noise.py" {
			t.Errorf("comment or string in noise.py reported as a reference: %+v", r)
		}
	}
}

func TestBlastRadiusDepth1IsDirectReferences(t *testing.T) {
	idx := buildTestIndex(t, fixtureRepo(t), IndexOptions{})
	got := idx.BlastRadius([]string{"compute"}, 1)
	want := []Reference{
		{Path: "compute.go", Line: 8, Text: "\treturn compute()"},
		{Path: "use_a.rs", Line: 2, Text: "\tlet _ = compute();"},
		{Path: "use_b.c", Line: 2, Text: "\treturn compute();"},
	}
	assertRefs(t, got, want)
}

func TestBlastRadiusDepth2AddsCallerOfCallers(t *testing.T) {
	idx := buildTestIndex(t, fixtureRepo(t), IndexOptions{})
	got := idx.BlastRadius([]string{"compute"}, 2)
	want := []Reference{
		{Path: "compute.go", Line: 8, Text: "\treturn compute()"},
		{Path: "use_a.rs", Line: 2, Text: "\tlet _ = compute();"},
		{Path: "use_b.c", Line: 2, Text: "\treturn compute();"},
		{Path: "use_a.rs", Line: 6, Text: "\tuse_a();"},
	}
	assertRefs(t, got, want)
}

func TestBuildIndexSkipsOversizeFileWithDiagnostic(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"compute.go": fileComputeGo,
		"huge.go":    "package huge\n\nfunc leftover() {}\n" + strings.Repeat("x", 2000),
	})
	idx := buildTestIndex(t, root, IndexOptions{MaxFileBytes: int64(len(fileComputeGo) + 32)})
	if !hasDiagnosticContaining(idx.Diagnostics, "huge.go") {
		t.Fatalf("Diagnostics = %v, want huge.go named as skipped", idx.Diagnostics)
	}
	if got := idx.DefinitionsOf("leftover"); len(got) != 0 {
		t.Errorf("oversize file was indexed: %v", formatDefs(got))
	}
	got := idx.DefinitionsOf("compute")
	if len(got) != 1 || got[0].Path != "compute.go" || got[0].StartLine != 3 {
		t.Errorf("compute definition lost while skipping oversize file: %v", formatDefs(got))
	}
}

func TestBuildIndexSyntaxErrorDoesNotFail(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"compute.go": fileComputeGo,
		"broken.go":  "package broken\nfunc (((\n",
	})
	idx, err := BuildIndex(gocontext.Background(), root, testParser(t), IndexOptions{})
	if err != nil {
		t.Fatalf("BuildIndex with a syntax-error file: %v", err)
	}
	got := idx.DefinitionsOf("compute")
	if len(got) != 1 || got[0].Path != "compute.go" || got[0].StartLine != 3 {
		t.Errorf("compute definition lost next to a syntax-error file: %v", formatDefs(got))
	}
}

func TestBuildIndexSkipsVendoredAndGenerated(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"compute.go":               fileComputeGo,
		"vendor/github.com/x/x.go": "package x\n\nfunc vendoredOnly() {}\n",
		"gen.go":                   "// Code generated by test. DO NOT EDIT.\npackage gen\n\nfunc generatedOnly() {}\n",
	})
	idx := buildTestIndex(t, root, IndexOptions{})
	if got := idx.DefinitionsOf("vendoredOnly"); len(got) != 0 {
		t.Errorf("vendored definition indexed: %v", formatDefs(got))
	}
	if got := idx.DefinitionsOf("generatedOnly"); len(got) != 0 {
		t.Errorf("generated definition indexed: %v", formatDefs(got))
	}
	got := idx.DefinitionsOf("compute")
	if len(got) != 1 || got[0].Path != "compute.go" {
		t.Errorf("compute definition missing: %v", formatDefs(got))
	}
}

func TestBuildIndexDoesNotFollowSymlinkOutOfRoot(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n\nfunc leaked() {}\n"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	root := writeRepo(t, map[string]string{"compute.go": fileComputeGo})
	link := filepath.Join(root, "link.go")
	if err := os.Symlink(outsideFile, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	idx := buildTestIndex(t, root, IndexOptions{})
	if got := idx.DefinitionsOf("leaked"); len(got) != 0 {
		t.Errorf("symlink out of root was followed: %v", formatDefs(got))
	}
}

func TestBuildIndexCancelled(t *testing.T) {
	ctx, cancel := gocontext.WithCancel(gocontext.Background())
	cancel()
	_, err := BuildIndex(ctx, fixtureRepo(t), testParser(t), IndexOptions{})
	if err == nil {
		t.Fatal("BuildIndex with cancelled context: err = nil, want error")
	}
	if !strings.Contains(err.Error(), gocontext.Canceled.Error()) && err != gocontext.Canceled {
		t.Errorf("error %q does not wrap context cancellation", err)
	}
}

func assertRefs(t *testing.T, got, want []Reference) {
	t.Helper()
	type key struct {
		path string
		line int
	}
	gotMap := make(map[key]Reference, len(got))
	for _, r := range got {
		k := key{r.Path, r.Line}
		if _, dup := gotMap[k]; dup {
			t.Errorf("duplicate reference %s:%d", r.Path, r.Line)
		}
		gotMap[k] = r
	}
	for _, w := range want {
		g, ok := gotMap[key{w.Path, w.Line}]
		if !ok {
			t.Errorf("missing reference %s:%d (%q)", w.Path, w.Line, w.Text)
			continue
		}
		if g.Text != w.Text {
			t.Errorf("%s:%d Text = %q, want %q", w.Path, w.Line, g.Text, w.Text)
		}
		delete(gotMap, key{w.Path, w.Line})
	}
	for _, extra := range gotMap {
		t.Errorf("unexpected reference %s:%d (%q)", extra.Path, extra.Line, extra.Text)
	}
}

func formatDefs(defs []lang.Symbol) string {
	if len(defs) == 0 {
		return "<none>"
	}
	parts := make([]string, 0, len(defs))
	for _, d := range defs {
		parts = append(parts, fmt.Sprintf("%s:%d %s", d.Path, d.StartLine, d.Name))
	}
	return strings.Join(parts, "; ")
}

func hasDiagnosticContaining(diags []string, needle string) bool {
	for _, d := range diags {
		if strings.Contains(d, needle) {
			return true
		}
	}
	return false
}
