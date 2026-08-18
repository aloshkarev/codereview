package lang

import (
	"slices"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestSourceTokensExcludesCommentsAndStrings(t *testing.T) {
	p := newTestParser(t)
	cases := []struct {
		lang model.Language
		src  string
		leak []string
		need []string
	}{
		{
			lang: model.LangGo,
			src:  "x := 1 // Mutex\ns := \"Lock\"\ny := realIdent\n",
			leak: []string{"Mutex", "Lock"},
			need: []string{"x", "s", "y", "realIdent"},
		},
		{
			lang: model.LangPython,
			src:  "x = 1 # threading\ns = \"eval\"\n\"\"\"spawn workers with threading\"\"\"\nuse(realIdent)\n",
			leak: []string{"threading", "eval", "spawn", "workers"},
			need: []string{"x", "s", "use", "realIdent"},
		},
		{
			lang: model.LangC,
			src:  "int x = 1; /* malloc */\nconst char *s = \"free\";\nrealIdent();\n",
			leak: []string{"malloc", "free"},
			need: []string{"x", "s", "realIdent"},
		},
		{
			lang: model.LangCPP,
			src:  "int x = 1; /* Mutex */\nauto s = \"thread\";\nrealIdent();\n",
			leak: []string{"Mutex", "thread"},
			need: []string{"x", "s", "realIdent"},
		},
		{
			lang: model.LangRust,
			src:  "let x = 1; // Mutex\nlet s = \"spawn\";\nrealIdent();\n",
			leak: []string{"Mutex", "spawn"},
			need: []string{"x", "s", "realIdent"},
		},
	}
	for _, tc := range cases {
		tok, err := p.SourceTokens(tc.lang, []byte(tc.src))
		if err != nil {
			t.Fatalf("%s: %v", tc.lang, err)
		}
		for _, name := range tc.leak {
			if tok.HasIdent(name) {
				t.Errorf("%s leaked %q from comment/string: idents=%v", tc.lang, name, occSummary(tok.Identifiers))
			}
			if strings.Contains(tok.CodeView, name) {
				t.Errorf("%s CodeView still contains %q: %q", tc.lang, name, tok.CodeView)
			}
		}
		for _, name := range tc.need {
			if !tok.HasIdent(name) {
				t.Errorf("%s missing %q in %v", tc.lang, name, occSummary(tok.Identifiers))
			}
		}
	}
}

func TestSourceTokensSameLineExceptPass(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangPython, []byte("except: pass\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	if !tok.ExceptPass {
		t.Fatalf("ExceptPass = false, kinds=%v", tok.Kinds)
	}
}

func TestSourceTokensMallocThroughInlineComment(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangC, []byte("/* old */ p = malloc(n);\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	if !tok.HasIdent("malloc") {
		t.Fatalf("malloc missing: %v kinds=%v", occSummary(tok.Identifiers), tok.Kinds)
	}
}

func TestSourceTokensStarDerefMalloc(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangC, []byte("* p = malloc(n);\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	if !tok.HasIdent("malloc") {
		t.Fatalf("malloc missing: %v", occSummary(tok.Identifiers))
	}
}

func TestSourceTokensCStaticVsExported(t *testing.T) {
	p := newTestParser(t)
	exp, err := p.SourceTokens(model.LangC, []byte("int process(int n) { return n+1; }\n"))
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if !exp.NonStaticFunc {
		t.Errorf("process NonStaticFunc=false, funcs=%v kinds=%v", exp.FuncNames, exp.Kinds)
	}
	if !slices.Contains(exp.FuncNames, "process") {
		t.Errorf("FuncNames=%v, want process", exp.FuncNames)
	}
	st, err := p.SourceTokens(model.LangC, []byte("static int hidden(int n) { return n; }\n"))
	if err != nil {
		t.Fatalf("hidden: %v", err)
	}
	if st.NonStaticFunc {
		t.Errorf("static hidden set NonStaticFunc, funcs=%v", st.FuncNames)
	}
}

func TestSourceTokensCPPClassName(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangCPP, []byte("class Widget { public: void run(); };\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	if !slices.Contains(tok.TypeNames, "Widget") {
		t.Errorf("TypeNames=%v, want Widget; kinds=%v", tok.TypeNames, tok.Kinds)
	}
}

func TestSourceTokensGoFieldTag(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangGo, []byte("type T struct { Name string `json:\"name\"` }\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	found := false
	for _, tag := range tok.FieldTags {
		if strings.Contains(tag, "json:") {
			found = true
		}
	}
	if !found {
		t.Errorf("FieldTags=%v, want json:", tok.FieldTags)
	}
}

func TestSourceTokensGoExportedFuncName(t *testing.T) {
	p := newTestParser(t)
	tok, err := p.SourceTokens(model.LangGo, []byte("func Public(a int) error { return nil }\n"))
	if err != nil {
		t.Fatalf("SourceTokens: %v", err)
	}
	if !slices.Contains(tok.FuncNames, "Public") {
		t.Errorf("FuncNames=%v, want Public", tok.FuncNames)
	}
}

func TestSourceTokensUnsupportedLanguage(t *testing.T) {
	p := newTestParser(t)
	_, err := p.SourceTokens(model.LangOther, []byte("x"))
	if err == nil {
		t.Fatal("expected error")
	}
}
