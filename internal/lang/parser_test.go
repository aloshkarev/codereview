package lang

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	ts "github.com/tree-sitter/go-tree-sitter"

	"gitlab.local/tools/codereview/internal/model"
)

func fixtureBytes(t *testing.T, rel string) []byte {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	p := filepath.Join(filepath.Dir(file), "..", "..", "test", "testdata", "fixtures", rel)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", rel, err)
	}
	return b
}

func newTestParser(t *testing.T) *Parser {
	t.Helper()
	p := NewParser()
	t.Cleanup(p.Close)
	return p
}

type wantSymbol struct {
	Name      string
	Kind      SymbolKind
	StartLine int
	EndLine   int
	NameLine  int
	Receiver  string
	SigPrefix string
}

func TestDefinitionsC(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "c/sample.c")
	got, err := p.Definitions(model.LangC, "c/sample.c", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	want := []wantSymbol{
		{Name: "SAMPLE_C_H", Kind: SymbolMacro, StartLine: 7, EndLine: 7, SigPrefix: "#define SAMPLE_C_H"},
		{Name: "MAX_ITEMS", Kind: SymbolMacro, StartLine: 9, EndLine: 9, SigPrefix: "#define MAX_ITEMS 16"},
		{Name: "Point", Kind: SymbolType, StartLine: 11, EndLine: 14, SigPrefix: "struct Point {"},
		{Name: "g_count", Kind: SymbolVariable, StartLine: 16, EndLine: 16, SigPrefix: "static int g_count;"},
		{Name: "add", Kind: SymbolFunction, StartLine: 18, EndLine: 21, SigPrefix: "int add(int a, int b)"},
		{Name: "sum_points", Kind: SymbolFunction, StartLine: 23, EndLine: 27, SigPrefix: "int sum_points(struct Point p)"},
		{Name: "main", Kind: SymbolFunction, StartLine: 29, EndLine: 40, SigPrefix: "int main(void)"},
		{Name: "Color", Kind: SymbolType, StartLine: 42, EndLine: 45, SigPrefix: "enum Color {"},
	}
	assertSymbols(t, "c/sample.c", got, want)
}

func TestDefinitionsCPP(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "cpp/sample.cpp")
	got, err := p.Definitions(model.LangCPP, "cpp/sample.cpp", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	want := []wantSymbol{
		{Name: "geom", Kind: SymbolNamespace, StartLine: 7, EndLine: 36, SigPrefix: "namespace geom {"},
		{Name: "Rect", Kind: SymbolType, StartLine: 9, EndLine: 25, SigPrefix: "class Rect {"},
		{Name: "width", Kind: SymbolField, StartLine: 11, EndLine: 11, SigPrefix: "int width;"},
		{Name: "area", Kind: SymbolMethod, StartLine: 13, EndLine: 15, SigPrefix: "int area() const {"},
		{Name: "grow", Kind: SymbolMethod, StartLine: 17, EndLine: 21, SigPrefix: "int grow(int delta) {"},
		{Name: "height_", Kind: SymbolField, StartLine: 24, EndLine: 24, SigPrefix: "int height_;"},
		{Name: "twice", Kind: SymbolFunction, StartLine: 27, EndLine: 30, NameLine: 28, SigPrefix: "template <typename T>"},
		{Name: "scale", Kind: SymbolFunction, StartLine: 32, EndLine: 34, SigPrefix: "int scale(int n) {"},
		{Name: "main", Kind: SymbolFunction, StartLine: 38, EndLine: 43, SigPrefix: "int main() {"},
		{Name: "Box", Kind: SymbolType, StartLine: 45, EndLine: 48, SigPrefix: "class Box {"},
		{Name: "side", Kind: SymbolField, StartLine: 47, EndLine: 47, SigPrefix: "int side;"},
		{Name: "volume", Kind: SymbolMethod, StartLine: 50, EndLine: 52, Receiver: "Box", SigPrefix: "int Box::volume() {"},
		{Name: "perimeter", Kind: SymbolMethod, StartLine: 54, EndLine: 56, Receiver: "geom::Rect", SigPrefix: "int geom::Rect::perimeter() const {"},
		{Name: "Color", Kind: SymbolType, StartLine: 58, EndLine: 61, SigPrefix: "enum Color {"},
		{Name: "free_fn", Kind: SymbolMethod, StartLine: 63, EndLine: 65, Receiver: "util", SigPrefix: "int util::free_fn() {"},
	}
	assertSymbols(t, "cpp/sample.cpp", got, want)
}

func TestDefinitionsRust(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "rust/sample.rs")
	got, err := p.Definitions(model.LangRust, "rust/sample.rs", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	want := []wantSymbol{
		{Name: "Counter", Kind: SymbolType, StartLine: 12, EndLine: 14, SigPrefix: "struct Counter {"},
		{Name: "new", Kind: SymbolMethod, StartLine: 17, EndLine: 19, Receiver: "Counter", SigPrefix: "fn new(value: i32) -> Self {"},
		{Name: "add", Kind: SymbolMethod, StartLine: 21, EndLine: 23, Receiver: "Counter", SigPrefix: "fn add(&self, n: i32) -> i32 {"},
		{Name: "Adder", Kind: SymbolType, StartLine: 26, EndLine: 28, SigPrefix: "trait Adder {"},
		{Name: "add_one", Kind: SymbolMethod, StartLine: 27, EndLine: 27, SigPrefix: "fn add_one(&self) -> i32;"},
		{Name: "total", Kind: SymbolFunction, StartLine: 30, EndLine: 33, SigPrefix: "fn total(c: &Counter) -> i32 {"},
		{Name: "main", Kind: SymbolFunction, StartLine: 35, EndLine: 39, SigPrefix: "fn main() {"},
		{Name: "Color", Kind: SymbolType, StartLine: 43, EndLine: 46, SigPrefix: "enum Color {"},
		{Name: "Alias", Kind: SymbolType, StartLine: 48, EndLine: 48, SigPrefix: "type Alias = i32;"},
	}
	assertSymbols(t, "rust/sample.rs", got, want)
}

func TestDefinitionsGo(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "go/sample.go")
	got, err := p.Definitions(model.LangGo, "go/sample.go", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	want := []wantSymbol{
		{Name: "Point", Kind: SymbolType, StartLine: 13, EndLine: 16, SigPrefix: "type Point struct {"},
		{Name: "Sum", Kind: SymbolMethod, StartLine: 18, EndLine: 21, Receiver: "Point", SigPrefix: "func (p Point) Sum() int {"},
		{Name: "add", Kind: SymbolFunction, StartLine: 23, EndLine: 26, SigPrefix: "func add(a, b int) int {"},
		{Name: "Combine", Kind: SymbolFunction, StartLine: 28, EndLine: 31, SigPrefix: "func Combine(p Point) int {"},
		{Name: "formatPoint", Kind: SymbolFunction, StartLine: 33, EndLine: 39, SigPrefix: "func formatPoint(p Point) string {"},
		{Name: "Speaker", Kind: SymbolType, StartLine: 43, EndLine: 45, SigPrefix: "type Speaker interface {"},
		{Name: "Alias", Kind: SymbolType, StartLine: 47, EndLine: 47, SigPrefix: "type Alias = int"},
	}
	assertSymbols(t, "go/sample.go", got, want)
}

func TestDefinitionsPython(t *testing.T) {
	p := newTestParser(t)
	src := fixtureBytes(t, "python/sample.py")
	got, err := p.Definitions(model.LangPython, "python/sample.py", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	want := []wantSymbol{
		{Name: "Counter", Kind: SymbolType, StartLine: 9, EndLine: 14, SigPrefix: "class Counter:"},
		{Name: "__init__", Kind: SymbolMethod, StartLine: 10, EndLine: 11, SigPrefix: "def __init__(self, value):"},
		{Name: "add", Kind: SymbolMethod, StartLine: 13, EndLine: 14, SigPrefix: "def add(self, n):"},
		{Name: "total", Kind: SymbolFunction, StartLine: 17, EndLine: 19, SigPrefix: "def total(c):"},
		{Name: "mark", Kind: SymbolFunction, StartLine: 22, EndLine: 23, SigPrefix: "def mark(fn):"},
		{Name: "tagged", Kind: SymbolFunction, StartLine: 26, EndLine: 28, NameLine: 27, SigPrefix: "@mark"},
		{Name: "unused_helper", Kind: SymbolFunction, StartLine: 31, EndLine: 33, SigPrefix: "def unused_helper():"},
		{Name: "origin_label", Kind: SymbolFunction, StartLine: 36, EndLine: 40, SigPrefix: "def origin_label():"},
	}
	assertSymbols(t, "python/sample.py", got, want)
}

func TestDefinitionsUnsupportedLanguage(t *testing.T) {
	p := newTestParser(t)
	got, err := p.Definitions(model.LangOther, "readme.md", []byte("# hi"))
	if err == nil {
		t.Fatalf("expected error for unsupported language, got %d symbols", len(got))
	}
	if !strings.Contains(err.Error(), string(model.LangOther)) {
		t.Errorf("error %q does not name language %q", err, model.LangOther)
	}
	if got != nil {
		t.Errorf("got symbols %v, want nil", got)
	}
}

func TestDefinitionsSyntaxErrorStillYieldsSymbols(t *testing.T) {
	p := newTestParser(t)
	src := []byte("package broken\n\nfunc ok() int { return 1 }\n\nfunc oops( {\n")
	got, err := p.Definitions(model.LangGo, "broken.go", src)
	if err != nil {
		t.Fatalf("Definitions on broken file: %v", err)
	}
	if len(got) < 1 || got[0].Name != "ok" || got[0].Kind != SymbolFunction {
		t.Fatalf("expected function ok among partial symbols, got %#v", got)
	}
}

func TestDefinitionsGoPointerReceiverStripsStar(t *testing.T) {
	p := newTestParser(t)
	src := []byte("package p\n\ntype T struct{}\n\nfunc (t *T) M() {}\n")
	got, err := p.Definitions(model.LangGo, "p.go", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	var method *Symbol
	for i := range got {
		if got[i].Name == "M" {
			method = &got[i]
			break
		}
	}
	if method == nil {
		t.Fatalf("method M not found in %#v", got)
	}
	if method.Kind != SymbolMethod {
		t.Errorf("Kind = %q, want %q", method.Kind, SymbolMethod)
	}
	if method.Receiver != "T" {
		t.Errorf("Receiver = %q, want %q", method.Receiver, "T")
	}
}

func TestSignatureTruncatedAt200Runes(t *testing.T) {
	p := newTestParser(t)
	long := strings.Repeat("x", 250)
	src := []byte("package p\n\nfunc " + long + "() {}\n")
	got, err := p.Definitions(model.LangGo, "long.go", src)
	if err != nil {
		t.Fatalf("Definitions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d symbols, want 1", len(got))
	}
	if got[0].Name != long {
		t.Errorf("Name = %q, want the 250-rune identifier", got[0].Name)
	}
	if n := len([]rune(got[0].Signature)); n != 200 {
		t.Errorf("Signature rune length = %d, want 200", n)
	}
}

func TestSupported(t *testing.T) {
	p := newTestParser(t)
	for _, lang := range []model.Language{model.LangC, model.LangCPP, model.LangRust, model.LangGo, model.LangPython} {
		if !p.Supported(lang) {
			t.Errorf("Supported(%q) = false, want true", lang)
		}
	}
	if p.Supported(model.LangOther) {
		t.Errorf("Supported(%q) = true, want false", model.LangOther)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	p := NewParser()
	p.Close()
	p.Close()
}

func TestDefinitionsEmptyFile(t *testing.T) {
	p := newTestParser(t)
	got, err := p.Definitions(model.LangGo, "empty.go", nil)
	if err != nil {
		t.Fatalf("Definitions(empty): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d symbols, want none: %s", len(got), formatSymbols(got))
	}
}

func TestDefinitionsCommentOnlyFile(t *testing.T) {
	p := newTestParser(t)
	src := []byte("// only a comment\n")
	got, err := p.Definitions(model.LangGo, "comment.go", src)
	if err != nil {
		t.Fatalf("Definitions(comment-only): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d symbols, want none: %s", len(got), formatSymbols(got))
	}
}

func TestCloseReturnsPromptlyAfterWithTreePanic(t *testing.T) {
	p := NewParser()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected injected panic")
			}
		}()
		_ = p.withTree(model.LangGo, []byte("package p\nfunc F() {}\n"), func(*ts.Tree, *langState) error {
			panic("injected")
		})
	}()
	done := make(chan struct{})
	go func() {
		p.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Parser.Close hung after recovered panic; parser was not released")
	}
}

func TestDefinitionsAfterClose(t *testing.T) {
	p := NewParser()
	src := []byte("package p\n\nfunc F() {}\n")
	got, err := p.Definitions(model.LangGo, "p.go", src)
	if err != nil {
		t.Fatalf("Definitions before Close: %v", err)
	}
	if len(got) != 1 || got[0].Name != "F" {
		t.Fatalf("pre-Close symbols = %#v, want function F", got)
	}
	p.Close()
	p.Close()
	_, err = p.Definitions(model.LangGo, "p.go", src)
	if err == nil {
		t.Fatal("Definitions after Close: want error, got nil")
	}
	if !strings.Contains(err.Error(), "closed") {
		t.Errorf("error %q does not say the parser is closed", err)
	}
}

func TestConcurrentDefinitionsAndEnclosing(t *testing.T) {
	p := newTestParser(t)
	type langCase struct {
		lang        model.Language
		rel         string
		src         []byte
		defs        []wantSymbol
		encloseLine int
		encloseName string
		encloseKind SymbolKind
		encloseRecv string
	}
	cases := []langCase{
		{
			lang: model.LangC, rel: "c/sample.c", src: fixtureBytes(t, "c/sample.c"),
			defs: []wantSymbol{
				{Name: "add", Kind: SymbolFunction, StartLine: 18, EndLine: 21},
				{Name: "main", Kind: SymbolFunction, StartLine: 29, EndLine: 40},
			},
			encloseLine: 20, encloseName: "add", encloseKind: SymbolFunction,
		},
		{
			lang: model.LangCPP, rel: "cpp/sample.cpp", src: fixtureBytes(t, "cpp/sample.cpp"),
			defs: []wantSymbol{
				{Name: "area", Kind: SymbolMethod, StartLine: 13, EndLine: 15},
				{Name: "volume", Kind: SymbolMethod, StartLine: 50, EndLine: 52, Receiver: "Box"},
				{Name: "perimeter", Kind: SymbolMethod, StartLine: 54, EndLine: 56, Receiver: "geom::Rect"},
			},
			encloseLine: 51, encloseName: "volume", encloseKind: SymbolMethod, encloseRecv: "Box",
		},
		{
			lang: model.LangRust, rel: "rust/sample.rs", src: fixtureBytes(t, "rust/sample.rs"),
			defs: []wantSymbol{
				{Name: "add", Kind: SymbolMethod, StartLine: 21, EndLine: 23, Receiver: "Counter"},
				{Name: "total", Kind: SymbolFunction, StartLine: 30, EndLine: 33},
			},
			encloseLine: 22, encloseName: "add", encloseKind: SymbolMethod, encloseRecv: "Counter",
		},
		{
			lang: model.LangGo, rel: "go/sample.go", src: fixtureBytes(t, "go/sample.go"),
			defs: []wantSymbol{
				{Name: "Point", Kind: SymbolType, StartLine: 13, EndLine: 16},
				{Name: "Sum", Kind: SymbolMethod, StartLine: 18, EndLine: 21, Receiver: "Point"},
			},
			encloseLine: 20, encloseName: "Sum", encloseKind: SymbolMethod, encloseRecv: "Point",
		},
		{
			lang: model.LangPython, rel: "python/sample.py", src: fixtureBytes(t, "python/sample.py"),
			defs: []wantSymbol{
				{Name: "Counter", Kind: SymbolType, StartLine: 9, EndLine: 14},
				{Name: "add", Kind: SymbolMethod, StartLine: 13, EndLine: 14},
			},
			encloseLine: 14, encloseName: "add", encloseKind: SymbolMethod,
		},
	}

	const workers = 16
	errCh := make(chan error, workers*len(cases))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		for _, tc := range cases {
			wg.Add(1)
			go func(tc langCase) {
				defer wg.Done()
				got, err := p.Definitions(tc.lang, tc.rel, tc.src)
				if err != nil {
					errCh <- fmt.Errorf("%s Definitions: %w", tc.lang, err)
					return
				}
				if err := missingSymbols(got, tc.defs); err != nil {
					errCh <- fmt.Errorf("%s Definitions: %w", tc.lang, err)
					return
				}
				sym, ok, err := p.EnclosingDefinition(tc.lang, tc.rel, tc.src, tc.encloseLine)
				if err != nil {
					errCh <- fmt.Errorf("%s EnclosingDefinition: %w", tc.lang, err)
					return
				}
				if !ok {
					errCh <- fmt.Errorf("%s EnclosingDefinition(%d): no symbol", tc.lang, tc.encloseLine)
					return
				}
				if sym.Name != tc.encloseName || sym.Kind != tc.encloseKind || sym.Receiver != tc.encloseRecv {
					errCh <- fmt.Errorf("%s EnclosingDefinition(%d) = %s (%s) recv=%q, want %s (%s) recv=%q",
						tc.lang, tc.encloseLine, sym.Name, sym.Kind, sym.Receiver, tc.encloseName, tc.encloseKind, tc.encloseRecv)
				}
			}(tc)
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func assertSymbols(t *testing.T, path string, got []Symbol, want []wantSymbol) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d symbols, want %d\n got=%s\nwant=%s", len(got), len(want), formatSymbols(got), formatWant(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Name != w.Name {
			t.Errorf("symbol[%d].Name = %q, want %q", i, g.Name, w.Name)
		}
		if g.Kind != w.Kind {
			t.Errorf("symbol[%d] %s Kind = %q, want %q", i, w.Name, g.Kind, w.Kind)
		}
		if g.Path != path {
			t.Errorf("symbol[%d] %s Path = %q, want %q", i, w.Name, g.Path, path)
		}
		if g.StartLine != w.StartLine || g.EndLine != w.EndLine {
			t.Errorf("symbol[%d] %s lines = %d-%d, want %d-%d", i, w.Name, g.StartLine, g.EndLine, w.StartLine, w.EndLine)
		}
		if g.StartLine < 1 || g.EndLine < g.StartLine {
			t.Errorf("symbol[%d] %s invalid 1-based range %d-%d", i, w.Name, g.StartLine, g.EndLine)
		}
		if g.NameLine < g.StartLine || g.NameLine > g.EndLine {
			t.Errorf("symbol[%d] %s NameLine = %d, want inside [%d, %d]", i, w.Name, g.NameLine, g.StartLine, g.EndLine)
		}
		if w.NameLine != 0 && g.NameLine != w.NameLine {
			t.Errorf("symbol[%d] %s NameLine = %d, want %d", i, w.Name, g.NameLine, w.NameLine)
		}
		if g.Receiver != w.Receiver {
			t.Errorf("symbol[%d] %s Receiver = %q, want %q", i, w.Name, g.Receiver, w.Receiver)
		}
		if w.SigPrefix != "" && !strings.HasPrefix(g.Signature, w.SigPrefix) {
			t.Errorf("symbol[%d] %s Signature = %q, want prefix %q", i, w.Name, g.Signature, w.SigPrefix)
		}
		if i > 0 && g.StartLine < got[i-1].StartLine {
			t.Errorf("symbols not in source order: %s@%d before %s@%d", g.Name, g.StartLine, got[i-1].Name, got[i-1].StartLine)
		}
	}
}

func formatSymbols(syms []Symbol) string {
	parts := make([]string, 0, len(syms))
	for _, s := range syms {
		parts = append(parts, s.Name+":"+string(s.Kind))
	}
	return strings.Join(parts, ", ")
}

func formatWant(want []wantSymbol) string {
	parts := make([]string, 0, len(want))
	for _, s := range want {
		parts = append(parts, s.Name+":"+string(s.Kind))
	}
	return strings.Join(parts, ", ")
}

func missingSymbols(got []Symbol, want []wantSymbol) error {
	byName := make(map[string]Symbol, len(got))
	for _, s := range got {
		byName[s.Name] = s
	}
	for _, w := range want {
		g, ok := byName[w.Name]
		if !ok {
			return fmt.Errorf("missing %s (%s) in %s", w.Name, w.Kind, formatSymbols(got))
		}
		if g.Kind != w.Kind {
			return fmt.Errorf("%s Kind = %q, want %q", w.Name, g.Kind, w.Kind)
		}
		if w.StartLine != 0 && (g.StartLine != w.StartLine || g.EndLine != w.EndLine) {
			return fmt.Errorf("%s lines = %d-%d, want %d-%d", w.Name, g.StartLine, g.EndLine, w.StartLine, w.EndLine)
		}
		if g.Receiver != w.Receiver {
			return fmt.Errorf("%s Receiver = %q, want %q", w.Name, g.Receiver, w.Receiver)
		}
	}
	return nil
}
