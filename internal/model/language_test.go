package model

import "testing"

func TestDetectLanguage(t *testing.T) {
	cases := []struct {
		path string
		want Language
	}{
		{"foo.c", LangC},
		{"src/app.c", LangC},
		// .h is ambiguous (C vs C++). The documented rule maps it to LangC;
		// a later task may refine this using file content.
		{"foo.h", LangC},
		{"include/api.h", LangC},
		{"foo.cc", LangCPP},
		{"foo.cpp", LangCPP},
		{"foo.cxx", LangCPP},
		{"foo.hpp", LangCPP},
		{"foo.hh", LangCPP},
		{"foo.hxx", LangCPP},
		{"lib.rs", LangRust},
		{"main.go", LangGo},
		{"pkg/x.go", LangGo},
		{"app.py", LangPython},
		{"app.pyi", LangPython},
		{"README.md", LangOther},
		{"Makefile", LangOther},
		{"foo.js", LangOther},
		{"foo", LangOther},
		{"", LangOther},
	}
	for _, tc := range cases {
		got := DetectLanguage(tc.path)
		if got != tc.want {
			t.Errorf("DetectLanguage(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
