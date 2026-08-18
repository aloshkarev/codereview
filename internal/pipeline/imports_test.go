package pipeline

import (
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestParseGoImportGroupNoSpace(t *testing.T) {
	src := []byte("package p\n\nimport(\n\t\"example.com/demo/internal/db\"\n)\n")
	got := parseImportEdges(model.LangGo, src)
	if len(got) != 1 || got[0].ImportPath != "example.com/demo/internal/db" {
		t.Fatalf("go import( = %+v, want grouped path", got)
	}
}

func TestParseGoImportGroupTwoSpaces(t *testing.T) {
	src := []byte("package p\n\nimport  (\n\talias \"example.com/demo/internal/db\"\n)\n")
	got := parseImportEdges(model.LangGo, src)
	if len(got) != 1 || got[0].ImportPath != "example.com/demo/internal/db" {
		t.Fatalf("go import  ( = %+v", got)
	}
}

func TestParsePythonMultiImport(t *testing.T) {
	src := []byte("import os, sys\n")
	got := parseImportEdges(model.LangPython, src)
	paths := map[string]bool{}
	for _, e := range got {
		paths[e.ImportPath] = true
	}
	if !paths["os"] || !paths["sys"] {
		t.Fatalf("python multi import = %+v, want os and sys", got)
	}
}

func TestParsePythonRelativeImportKeepsDots(t *testing.T) {
	src := []byte("from ..db import Open\nfrom . import foo\nfrom .foo import x\n")
	got := parseImportEdges(model.LangPython, src)
	if len(got) < 3 {
		t.Fatalf("python relative imports = %+v, want three edges", got)
	}
}

func TestParseRustPubUseAndCratePath(t *testing.T) {
	src := []byte("pub use crate::db::Open;\nuse crate::db::{Open, Close};\n")
	got := parseImportEdges(model.LangRust, src)
	if len(got) < 2 {
		t.Fatalf("rust use = %+v, want pub use and nested use", got)
	}
	for _, e := range got {
		if strings.Contains(e.ImportPath, "::") {
			t.Errorf("rust import kept :: : %q", e.ImportPath)
		}
		if !strings.Contains(e.ImportPath, "db") {
			t.Errorf("rust import missing db: %q", e.ImportPath)
		}
	}
}

func TestParseCIncludeWithSpace(t *testing.T) {
	src := []byte("# include \"../db/db.h\"\n")
	got := parseImportEdges(model.LangC, src)
	if len(got) != 1 || got[0].ImportPath != "../db/db.h" {
		t.Fatalf("c # include = %+v", got)
	}
}

func TestParseRustCfgModIsSkipped(t *testing.T) {
	src := []byte("#[cfg(feature = \"db\")]\nmod db;\n")
	got := parseImportEdges(model.LangRust, src)
	for _, e := range got {
		if e.ImportPath == "db" {
			t.Fatalf("cfg-gated mod was parsed (would false-fire): %+v", got)
		}
	}
}

func TestResolvePythonRelativeImport(t *testing.T) {
	got := resolveImportPath(model.LangPython, "internal/service/api.py", "..db")
	if got != "internal/db" {
		t.Errorf("resolved = %q, want internal/db", got)
	}
	got = resolveImportPath(model.LangPython, "internal/service/api.py", ".foo")
	if got != "internal/service/foo" {
		t.Errorf("resolved .foo = %q, want internal/service/foo", got)
	}
}
