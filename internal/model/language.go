package model

import (
	"path/filepath"
	"strings"
)

type Language string

const (
	LangC      Language = "c"
	LangCPP    Language = "cpp"
	LangRust   Language = "rust"
	LangGo     Language = "go"
	LangPython Language = "python"
	LangOther  Language = "other"
)

func (l Language) String() string { return string(l) }

// DetectLanguage maps a file path to a Language by extension.
// .h maps to LangC: C++ headers also use .h, but extension-only detection cannot
// tell them apart. A later task may refine this using file content.
func DetectLanguage(path string) Language {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".c", ".h":
		return LangC
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx":
		return LangCPP
	case ".rs":
		return LangRust
	case ".go":
		return LangGo
	case ".py", ".pyi":
		return LangPython
	default:
		return LangOther
	}
}
