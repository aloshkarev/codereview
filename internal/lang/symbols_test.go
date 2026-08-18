package lang

import (
	"slices"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestEnclosingDefinitionOutOfLineCPP(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "cpp/sample.cpp")
	cases := []struct {
		line  int
		name  string
		recv  string
		kind  SymbolKind
		start int
		end   int
	}{
		{51, "volume", "Box", SymbolMethod, 50, 52},
		{55, "perimeter", "geom::Rect", SymbolMethod, 54, 56},
	}
	for _, tc := range cases {
		sym, ok, err := p.EnclosingDefinition(model.LangCPP, "cpp/sample.cpp", src, tc.line)
		if err != nil {
			t.Fatalf("EnclosingDefinition line %d: %v", tc.line, err)
		}
		if !ok {
			t.Fatalf("line %d: expected enclosing out-of-line method %s", tc.line, tc.name)
		}
		if sym.Name != tc.name || sym.Kind != tc.kind || sym.Receiver != tc.recv {
			t.Errorf("line %d: got %s (%s) recv=%q, want %s (%s) recv=%q",
				tc.line, sym.Name, sym.Kind, sym.Receiver, tc.name, tc.kind, tc.recv)
		}
		if sym.StartLine != tc.start || sym.EndLine != tc.end {
			t.Errorf("line %d: %s range %d-%d, want %d-%d", tc.line, tc.name, sym.StartLine, sym.EndLine, tc.start, tc.end)
		}
	}
}

func TestEnclosingDefinitionInnermostCPP(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "cpp/sample.cpp")
	sym, ok, err := p.EnclosingDefinition(model.LangCPP, "cpp/sample.cpp", src, 14)
	if err != nil {
		t.Fatalf("EnclosingDefinition: %v", err)
	}
	if !ok {
		t.Fatal("expected a definition for line 14")
	}
	if sym.Name != "area" || sym.Kind != SymbolMethod {
		t.Errorf("got %s (%s), want method area (innermost, not Rect or geom)", sym.Name, sym.Kind)
	}
}

func TestEnclosingDefinitionInnermostPython(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "python/sample.py")
	sym, ok, err := p.EnclosingDefinition(model.LangPython, "python/sample.py", src, 11)
	if err != nil {
		t.Fatalf("EnclosingDefinition: %v", err)
	}
	if !ok {
		t.Fatal("expected a definition for line 11")
	}
	if sym.Name != "__init__" || sym.Kind != SymbolMethod {
		t.Errorf("got %s (%s), want method __init__ (innermost, not Counter)", sym.Name, sym.Kind)
	}
}

func TestEnclosingDefinitionBodyEachLanguage(t *testing.T) {
	p := newTestParser(t)
	cases := []struct {
		lang     model.Language
		rel      string
		line     int
		wantName string
		wantKind SymbolKind
	}{
		{model.LangC, "c/sample.c", 20, "add", SymbolFunction},
		{model.LangCPP, "cpp/sample.cpp", 19, "grow", SymbolMethod},
		{model.LangRust, "rust/sample.rs", 22, "add", SymbolMethod},
		{model.LangGo, "go/sample.go", 20, "Sum", SymbolMethod},
		{model.LangPython, "python/sample.py", 14, "add", SymbolMethod},
	}
	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			src := fixtureBytes(t, tc.rel)
			sym, ok, err := p.EnclosingDefinition(tc.lang, tc.rel, src, tc.line)
			if err != nil {
				t.Fatalf("EnclosingDefinition: %v", err)
			}
			if !ok {
				t.Fatal("expected enclosing definition")
			}
			if sym.Name != tc.wantName || sym.Kind != tc.wantKind {
				t.Errorf("got %s (%s), want %s (%s)", sym.Name, sym.Kind, tc.wantName, tc.wantKind)
			}
		})
	}
}

func TestEnclosingDefinitionFileScope(t *testing.T) {
	p := newTestParser(t)
	cases := []struct {
		lang model.Language
		rel  string
		line int
	}{
		{model.LangC, "c/sample.c", 5},
		{model.LangCPP, "cpp/sample.cpp", 2},
		{model.LangRust, "rust/sample.rs", 41},
		{model.LangGo, "go/sample.go", 11},
		{model.LangPython, "python/sample.py", 43},
	}
	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			src := fixtureBytes(t, tc.rel)
			sym, ok, err := p.EnclosingDefinition(tc.lang, tc.rel, src, tc.line)
			if err != nil {
				t.Fatalf("EnclosingDefinition: %v", err)
			}
			if ok {
				t.Errorf("got enclosing %s (%s) for file-scope line %d, want none", sym.Name, sym.Kind, tc.line)
			}
		})
	}
}

func TestEnclosingDefinitionUnsupportedLanguage(t *testing.T) {
	p := newTestParser(t)
	_, ok, err := p.EnclosingDefinition(model.LangOther, "x.js", []byte("x"), 1)
	if err == nil {
		t.Fatal("expected error for unsupported language")
	}
	if ok {
		t.Error("ok = true, want false")
	}
	if !strings.Contains(err.Error(), string(model.LangOther)) {
		t.Errorf("error %q does not name language %q", err, model.LangOther)
	}
}

func TestReferencedIdentifiersCallSite(t *testing.T) {
	p := newTestParser(t)
	cases := []struct {
		lang      model.Language
		rel       string
		startLine int
		endLine   int
		mustHave  []string
		mustNot   []string
	}{
		{model.LangC, "c/sample.c", 26, 26, []string{"add", "p", "x", "y"}, []string{"return", "int"}},
		{model.LangCPP, "cpp/sample.cpp", 33, 33, []string{"twice", "n"}, []string{"return"}},
		{model.LangRust, "rust/sample.rs", 32, 32, []string{"add", "c"}, []string{"fn", "let"}},
		{model.LangGo, "go/sample.go", 30, 30, []string{"add", "p", "Sum"}, []string{"return", "func"}},
		{model.LangPython, "python/sample.py", 19, 19, []string{"add", "c"}, []string{"return", "def"}},
	}
	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			src := fixtureBytes(t, tc.rel)
			got, err := p.ReferencedIdentifiers(tc.lang, src, tc.startLine, tc.endLine)
			if err != nil {
				t.Fatalf("ReferencedIdentifiers: %v", err)
			}
			if !slices.IsSorted(got) {
				t.Errorf("result is not sorted: %v", got)
			}
			if hasDup(got) {
				t.Errorf("result has duplicates: %v", got)
			}
			for _, name := range tc.mustHave {
				if !slices.Contains(got, name) {
					t.Errorf("missing %q in %v", name, got)
				}
			}
			for _, name := range tc.mustNot {
				if slices.Contains(got, name) {
					t.Errorf("unexpected keyword %q in %v", name, got)
				}
			}
		})
	}
}

func TestReferencedIdentifiersExcludesOwnNameInBody(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "go/sample.go")
	got, err := p.ReferencedIdentifiers(model.LangGo, src, 24, 25)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	if slices.Contains(got, "add") {
		t.Errorf("body-only range included definition name add: %v", got)
	}
	for _, name := range []string{"a", "b"} {
		if !slices.Contains(got, name) {
			t.Errorf("missing %q in %v", name, got)
		}
	}
}

func TestReferencedIdentifiersSkipsCommentsAndStrings(t *testing.T) {
	p := newTestParser(t)
	src := []byte("package p\n\nfunc f() {\n\t// hiddenIdent\n\t_ = \"stringIdent\"\n\tuse(realIdent)\n}\n")
	got, err := p.ReferencedIdentifiers(model.LangGo, src, 3, 6)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	if slices.Contains(got, "hiddenIdent") || slices.Contains(got, "stringIdent") {
		t.Errorf("comment or string identifier leaked: %v", got)
	}
	if !slices.Contains(got, "use") || !slices.Contains(got, "realIdent") {
		t.Errorf("missing call identifiers in %v", got)
	}
}

func TestReferencedIdentifiersSkipsCommentsAndStringsPython(t *testing.T) {
	p := newTestParser(t)
	src := []byte("def f():\n    # hiddenIdent\n    x = \"stringIdent\"\n    use(realIdent)\n")
	got, err := p.ReferencedIdentifiers(model.LangPython, src, 1, 4)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	if slices.Contains(got, "hiddenIdent") || slices.Contains(got, "stringIdent") {
		t.Errorf("comment or string identifier leaked: %v", got)
	}
	if !slices.Contains(got, "use") || !slices.Contains(got, "realIdent") {
		t.Errorf("missing call identifiers in %v", got)
	}
}

func TestReferencedIdentifiersSkipsCommentsAndStringsCPP(t *testing.T) {
	p := newTestParser(t)
	src := []byte("int f() {\n  // hiddenIdent\n  auto s = \"stringIdent\";\n  use(realIdent);\n}\n")
	got, err := p.ReferencedIdentifiers(model.LangCPP, src, 1, 5)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	if slices.Contains(got, "hiddenIdent") || slices.Contains(got, "stringIdent") {
		t.Errorf("comment or string identifier leaked: %v", got)
	}
	if !slices.Contains(got, "use") || !slices.Contains(got, "realIdent") {
		t.Errorf("missing call identifiers in %v", got)
	}
}

func TestReferencedIdentifiersInvertedRangeIsEmpty(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "go/sample.go")
	got, err := p.ReferencedIdentifiers(model.LangGo, src, 30, 1)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("inverted range (startLine > endLine) returned %v, want empty (empty intersection)", got)
	}
}

func TestReferencedIdentifiersNegativeStartHasNoLowerBound(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "go/sample.go")
	got, err := p.ReferencedIdentifiers(model.LangGo, src, -5, 30)
	if err != nil {
		t.Fatalf("ReferencedIdentifiers: %v", err)
	}
	// Lines are 1-based; a negative start cannot match any node before line 1,
	// so this is the same window as starting at line 1. The Combine call site
	// on line 30 must still be visible.
	for _, name := range []string{"add", "p", "Sum"} {
		if !slices.Contains(got, name) {
			t.Errorf("missing %q in %v", name, got)
		}
	}
}

func TestEnclosingDefinitionLineZeroAndPastEOF(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "go/sample.go")
	for _, line := range []int{0, 10000} {
		sym, ok, err := p.EnclosingDefinition(model.LangGo, "go/sample.go", src, line)
		if err != nil {
			t.Fatalf("EnclosingDefinition(%d): %v", line, err)
		}
		if ok {
			t.Errorf("line %d: got enclosing %s (%s), want none (not a 1-based line in the file)", line, sym.Name, sym.Kind)
		}
	}
}

func TestEnclosingDefinitionEmptyAndCommentOnly(t *testing.T) {
	p := newTestParser(t)
	cases := []struct {
		name string
		src  []byte
		line int
	}{
		{"empty", nil, 1},
		{"comment-only", []byte("// only a comment\n"), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sym, ok, err := p.EnclosingDefinition(model.LangGo, "x.go", tc.src, tc.line)
			if err != nil {
				t.Fatalf("EnclosingDefinition: %v", err)
			}
			if ok {
				t.Errorf("got enclosing %s (%s), want none", sym.Name, sym.Kind)
			}
		})
	}
}

func TestCPPNamespaceQualifiedFreeFunctionIsMethod(t *testing.T) {
	p := newTestParser(t)
	src := []byte("int ns::free_fn() { return 0; }\n")
	got, err := p.Definitions(model.LangCPP, "ns.cpp", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d symbols, want 1: %s", len(got), formatSymbols(got))
	}
	s := got[0]
	if s.Name != "free_fn" || s.Kind != SymbolMethod || s.Receiver != "ns" {
		t.Errorf("got %s (%s) recv=%q, want free_fn (method) recv=%q", s.Name, s.Kind, s.Receiver, "ns")
	}
}

func TestReferencedIdentifiersUnsupportedLanguage(t *testing.T) {
	p := newTestParser(t)
	_, err := p.ReferencedIdentifiers(model.LangOther, []byte("x"), 1, 1)
	if err == nil {
		t.Fatal("expected error for unsupported language")
	}
	if !strings.Contains(err.Error(), string(model.LangOther)) {
		t.Errorf("error %q does not name language %q", err, model.LangOther)
	}
}

func hasDup(ss []string) bool {
	seen := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		if _, ok := seen[s]; ok {
			return true
		}
		seen[s] = struct{}{}
	}
	return false
}
