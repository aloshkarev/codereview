package model

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
)

// NormalizeCode collapses runs of whitespace outside string literals to a
// single space and trims the result. Double-quoted strings and single-quoted
// characters (including backslash escapes) keep their interior bytes intact.
//
// Limit: Go raw strings (`...`) and Python triple-quoted strings are not
// recognised as literals, so whitespace inside them is collapsed. Identical
// input still yields identical output because the transform is deterministic.
func NormalizeCode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inDouble, inSingle := false, false
	escape := false
	pendingSpace := false
	for _, r := range s {
		if inDouble || inSingle {
			b.WriteRune(r)
			if escape {
				escape = false
				continue
			}
			if r == '\\' {
				escape = true
				continue
			}
			if inDouble && r == '"' {
				inDouble = false
			} else if inSingle && r == '\'' {
				inSingle = false
			}
			continue
		}
		if unicode.IsSpace(r) {
			pendingSpace = true
			continue
		}
		if pendingSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		pendingSpace = false
		switch r {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ComputeFingerprint is the stable identity of one finding: SHA-256 of
// ruleID, path, and NormalizeCode(code), encoded as 64 lowercase hex
// characters. Line numbers are not part of the identity, so a line shift
// updates the existing comment. Path is: renaming a file produces a new
// fingerprint, a new inline comment, and a resolve of the old discussion.
func ComputeFingerprint(ruleID, path, code string) string {
	sum := sha256.Sum256([]byte(ruleID + "\x00" + path + "\x00" + NormalizeCode(code)))
	return hex.EncodeToString(sum[:])
}
