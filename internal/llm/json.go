package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

func ExtractJSON(text string) (json.RawMessage, error) {
	s := stripThinkBlocks(text)
	raw, err := firstJSONValue([]byte(s))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func stripThinkBlocks(s string) string {
	for {
		start := strings.Index(s, "<think>")
		if start < 0 {
			return s
		}
		end := strings.Index(s[start:], "</think>")
		if end < 0 {
			return s[:start]
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
}

func firstJSONValue(b []byte) (json.RawMessage, error) {
	sawCandidate := false
	for start := 0; start < len(b); start++ {
		c := b[start]
		if c != '{' && c != '[' {
			continue
		}
		sawCandidate = true
		n, err := scanBalanced(b[start:])
		if err != nil {
			// Prose and code snippets routinely contain a brace before the
			// payload. Resume at the next candidate; fail only if none is
			// both balanced and json.Valid.
			continue
		}
		raw := bytes.TrimSpace(b[start : start+n])
		if !json.Valid(raw) {
			continue
		}
		out := make(json.RawMessage, len(raw))
		copy(out, raw)
		return out, nil
	}
	detail := "no JSON object or array in model output"
	if sawCandidate {
		detail = "truncated or invalid JSON"
	}
	return nil, &SchemaError{Path: "$", Detail: detail}
}

func scanBalanced(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, fmt.Errorf("llm: truncated JSON")
	}
	var stack []byte
	inString := false
	escape := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inString {
			if escape {
				escape = false
				continue
			}
			if c == '\\' {
				escape = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != c {
				return 0, fmt.Errorf("llm: truncated JSON")
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("llm: truncated JSON")
}
