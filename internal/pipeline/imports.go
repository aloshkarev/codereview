package pipeline

import (
	"bufio"
	"path/filepath"
	"strings"
	"unicode"

	"gitlab.local/tools/codereview/internal/model"
)

type importEdge struct {
	ImportPath string
	Line       int
	Text       string
}

func parseImportEdges(lang model.Language, src []byte) []importEdge {
	switch lang {
	case model.LangGo:
		return parseGoImports(src)
	case model.LangPython:
		return parsePythonImports(src)
	case model.LangRust:
		return parseRustImports(src)
	case model.LangC, model.LangCPP:
		return parseCIncludes(src)
	default:
		return nil
	}
}

func parseGoImports(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	inGroup := false
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if inGroup {
			if trim == ")" {
				inGroup = false
				continue
			}
			if p, ok := goImportPath(trim); ok {
				out = append(out, importEdge{ImportPath: p, Line: lineNo, Text: raw})
			}
			continue
		}
		if trim == "import (" {
			inGroup = true
			continue
		}
		if strings.HasPrefix(trim, "import ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trim, "import "))
			if p, ok := goImportPath(rest); ok {
				out = append(out, importEdge{ImportPath: p, Line: lineNo, Text: raw})
			}
		}
	}
	return out
}

func goImportPath(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "//") {
		return "", false
	}
	if i := strings.Index(s, "\""); i >= 0 {
		rest := s[i+1:]
		j := strings.Index(rest, "\"")
		if j < 0 {
			return "", false
		}
		p := rest[:j]
		if p == "" {
			return "", false
		}
		return p, true
	}
	return "", false
}

func parsePythonImports(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if strings.HasPrefix(trim, "from ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trim, "from "))
			mod, _, _ := strings.Cut(rest, " import ")
			mod = strings.TrimSpace(mod)
			if mod != "" && mod != "." {
				out = append(out, importEdge{ImportPath: strings.ReplaceAll(mod, ".", "/"), Line: lineNo, Text: raw})
			}
			continue
		}
		if strings.HasPrefix(trim, "import ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trim, "import "))
			mod, _, _ := strings.Cut(rest, " as ")
			mod, _, _ = strings.Cut(mod, ",")
			mod = strings.TrimSpace(mod)
			if mod != "" {
				out = append(out, importEdge{ImportPath: strings.ReplaceAll(mod, ".", "/"), Line: lineNo, Text: raw})
			}
		}
	}
	return out
}

func parseRustImports(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if strings.HasPrefix(trim, "use ") {
			rest := strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(trim, "use ")), ";")
			rest = strings.TrimSuffix(rest, "::")
			if rest != "" {
				out = append(out, importEdge{ImportPath: rest, Line: lineNo, Text: raw})
			}
			continue
		}
		if strings.HasPrefix(trim, "mod ") {
			rest := strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(trim, "mod ")), ";")
			if rest != "" {
				out = append(out, importEdge{ImportPath: rest, Line: lineNo, Text: raw})
			}
		}
	}
	return out
}

func parseCIncludes(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if !strings.HasPrefix(trim, "#include") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trim, "#include"))
		if !strings.HasPrefix(rest, "\"") {
			continue
		}
		rest = rest[1:]
		j := strings.Index(rest, "\"")
		if j < 0 {
			continue
		}
		p := rest[:j]
		if p == "" {
			continue
		}
		out = append(out, importEdge{ImportPath: filepath.ToSlash(p), Line: lineNo, Text: raw})
	}
	return out
}

func isExportedSymbol(lang model.Language, name, signature string) bool {
	if name == "" {
		return false
	}
	switch lang {
	case model.LangGo:
		r := []rune(name)[0]
		return unicode.IsUpper(r)
	case model.LangPython:
		return !strings.HasPrefix(name, "_")
	case model.LangRust:
		trim := strings.TrimSpace(signature)
		return strings.HasPrefix(trim, "pub ") || strings.HasPrefix(trim, "pub(") || strings.Contains(trim, " pub ")
	case model.LangC, model.LangCPP:
		return !strings.Contains(signature, "static ")
	default:
		return false
	}
}

func isTestPath(path string) bool {
	slash := filepath.ToSlash(path)
	base := filepath.Base(slash)
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, "_test.rs") {
		return true
	}
	if strings.HasSuffix(base, "_test.c") || strings.HasSuffix(base, "_test.cpp") || strings.HasSuffix(base, "_test.cc") {
		return true
	}
	if strings.HasPrefix(base, "test_") && (strings.HasSuffix(base, ".py") || strings.HasSuffix(base, ".c") || strings.HasSuffix(base, ".cpp")) {
		return true
	}
	if strings.HasSuffix(base, "_test.py") {
		return true
	}
	if strings.Contains(slash, "/tests/") {
		return true
	}
	return false
}
