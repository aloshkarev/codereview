package gitdiff

import (
	"path/filepath"
	"regexp"
	"strings"
)

type Options struct {
	IncludeGenerated bool
	IncludeVendored  bool
	MaxFiles         int
}

var generatedHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// IsVendored reports whether path contains a well-known vendored or build-output
// directory segment. Matching is by path segment, so internal/vendorish/x.go is not vendored.
func IsVendored(path string) bool {
	segs := strings.Split(filepath.ToSlash(path), "/")
	for i, s := range segs {
		switch s {
		case "vendor", "third_party", "node_modules", ".git":
			return true
		case "target":
			if i+1 < len(segs) && segs[i+1] == "debug" {
				return true
			}
		}
	}
	return false
}

// IsGenerated inspects at most the first 1 KiB of head. When head is nil or
// empty the decision is path-only, and we return false: there is no path-based
// generated-file convention worth guessing at.
func IsGenerated(path string, head []byte) bool {
	_ = path
	if len(head) == 0 {
		return false
	}
	if len(head) > 1024 {
		head = head[:1024]
	}
	if strings.Contains(string(head), "@generated") {
		return true
	}
	for _, line := range strings.Split(string(head), "\n") {
		line = strings.TrimRight(line, "\r")
		if generatedHeader.MatchString(line) {
			return true
		}
	}
	return false
}
