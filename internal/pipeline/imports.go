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
		if !strings.HasPrefix(trim, "import") {
			continue
		}
		rest := strings.TrimSpace(trim[len("import"):])
		if strings.HasPrefix(rest, "(") {
			inGroup = true
			after := strings.TrimSpace(strings.TrimPrefix(rest, "("))
			if p, ok := goImportPath(after); ok {
				out = append(out, importEdge{ImportPath: p, Line: lineNo, Text: raw})
			}
			continue
		}
		if p, ok := goImportPath(rest); ok {
			out = append(out, importEdge{ImportPath: p, Line: lineNo, Text: raw})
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
			mod, names, found := strings.Cut(rest, " import ")
			mod = strings.TrimSpace(mod)
			if !found || mod == "" {
				continue
			}
			if mod == "." {
				for _, name := range pythonImportedNames(names) {
					out = append(out, importEdge{ImportPath: "." + name, Line: lineNo, Text: raw})
				}
				continue
			}
			out = append(out, importEdge{ImportPath: mod, Line: lineNo, Text: raw})
			continue
		}
		if strings.HasPrefix(trim, "import ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trim, "import "))
			for _, part := range strings.Split(rest, ",") {
				mod, _, _ := strings.Cut(strings.TrimSpace(part), " as ")
				mod = strings.TrimSpace(mod)
				if mod != "" {
					out = append(out, importEdge{ImportPath: mod, Line: lineNo, Text: raw})
				}
			}
		}
	}
	return out
}

func pythonImportedNames(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(part), " as ")
		name = strings.TrimSpace(name)
		if name != "" && name != "*" {
			out = append(out, name)
		}
	}
	return out
}

func parseRustImports(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	prev := ""
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if trim == "" {
			continue
		}
		cfgGated := strings.HasPrefix(prev, "#[cfg")
		prev = trim
		_, rest, ok := rustUseOrMod(trim)
		if !ok {
			continue
		}
		if cfgGated {
			continue
		}
		path := rustPathToSlash(rest)
		if path == "" {
			continue
		}
		out = append(out, importEdge{ImportPath: path, Line: lineNo, Text: raw})
	}
	return out
}

func rustUseOrMod(trim string) (kw, rest string, ok bool) {
	s := strings.TrimSpace(trim)
	if strings.HasPrefix(s, "pub ") {
		s = strings.TrimSpace(s[len("pub "):])
	} else if strings.HasPrefix(s, "pub(") {
		if i := strings.Index(s, ")"); i >= 0 {
			s = strings.TrimSpace(s[i+1:])
		}
	}
	switch {
	case strings.HasPrefix(s, "use "):
		return "use", strings.TrimSpace(s[len("use "):]), true
	case strings.HasPrefix(s, "mod "):
		return "mod", strings.TrimSpace(s[len("mod "):]), true
	default:
		return "", "", false
	}
}

func rustPathToSlash(p string) string {
	p = strings.TrimSpace(strings.TrimSuffix(p, ";"))
	if i := strings.Index(p, "{"); i >= 0 {
		p = strings.TrimSpace(p[:i])
		p = strings.TrimSuffix(p, "::")
	}
	p = strings.TrimSuffix(p, "::")
	for {
		switch {
		case strings.HasPrefix(p, "crate::"):
			p = p[len("crate::"):]
		case strings.HasPrefix(p, "self::"):
			p = p[len("self::"):]
		case strings.HasPrefix(p, "super::"):
			p = p[len("super::"):]
		case strings.HasPrefix(p, "::"):
			p = p[2:]
		default:
			return strings.ReplaceAll(p, "::", "/")
		}
	}
}

func parseCIncludes(src []byte) []importEdge {
	var out []importEdge
	sc := bufio.NewScanner(strings.NewReader(string(src)))
	lineNo := 0
	ifDepth := 0
	guard := ""
	sawGuardDefine := false
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(raw)
		if !strings.HasPrefix(trim, "#") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trim, "#"))
		directive, arg, _ := strings.Cut(rest, " ")
		directive = strings.ToLower(strings.TrimSpace(directive))
		arg = strings.TrimSpace(arg)
		switch directive {
		case "ifndef":
			if ifDepth == 0 && guard == "" {
				guard = strings.TrimSpace(strings.Trim(arg, "()"))
			}
			ifDepth++
		case "if":
			if ifDepth == 0 && guard == "" && strings.Contains(strings.ToLower(arg), "defined") {
				guard = "if-defined"
			}
			ifDepth++
		case "ifdef":
			ifDepth++
		case "define":
			if guard != "" && !sawGuardDefine && ifDepth == 1 {
				name, _, _ := strings.Cut(arg, " ")
				if name == guard {
					sawGuardDefine = true
				}
			}
		case "endif":
			if ifDepth > 0 {
				ifDepth--
			}
			if ifDepth == 0 {
				guard = ""
				sawGuardDefine = false
			}
		case "include":
			bodyDepth := ifDepth
			if guard != "" && sawGuardDefine && ifDepth >= 1 {
				bodyDepth = ifDepth - 1
			}
			if bodyDepth > 0 {
				continue
			}
			if p, ok := cQuotedInclude(arg); ok {
				out = append(out, importEdge{ImportPath: p, Line: lineNo, Text: raw})
			}
		}
	}
	return out
}

func cQuotedInclude(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if !strings.HasPrefix(arg, "\"") {
		return "", false
	}
	rest := arg[1:]
	j := strings.Index(rest, "\"")
	if j < 0 {
		return "", false
	}
	p := filepath.ToSlash(rest[:j])
	if p == "" {
		return "", false
	}
	return p, true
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
