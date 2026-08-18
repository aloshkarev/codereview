package rules

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

var unsupportedSchemaKeywords = []string{
	"$ref", "$defs", "definitions",
	"oneOf", "anyOf", "allOf", "not",
	"if", "then", "else",
	"pattern", "format", "const",
	"minLength", "maxLength", "minimum", "maximum",
	"minItems", "maxItems", "uniqueItems",
	"prefixItems", "dependentRequired",
}

// UnsupportedSchemaKeywords reports JSON-Schema constructs that
// internal/llm.Validate does not enforce. Pack schemas must not use them.
func UnsupportedSchemaKeywords(raw json.RawMessage) []string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []string{"invalid json"}
	}
	found := map[string]struct{}{}
	walkSchemaKeywords(v, found)
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func walkSchemaKeywords(v any, found map[string]struct{}) {
	switch n := v.(type) {
	case map[string]any:
		for k, sub := range n {
			for _, u := range unsupportedSchemaKeywords {
				if k == u {
					found[k] = struct{}{}
				}
			}
			if k == "additionalProperties" {
				if _, isBool := sub.(bool); !isBool && sub != nil {
					found["additionalProperties(schema)"] = struct{}{}
				}
			}
			if k == "items" {
				if _, isArr := sub.([]any); isArr {
					found["items(tuple)"] = struct{}{}
				}
			}
			walkSchemaKeywords(sub, found)
		}
	case []any:
		for _, sub := range n {
			walkSchemaKeywords(sub, found)
		}
	}
}

func schemaKeywordError(raw json.RawMessage) error {
	ks := UnsupportedSchemaKeywords(raw)
	if len(ks) == 0 {
		return nil
	}
	return fmt.Errorf("schema uses unsupported keywords %s", strings.Join(ks, ", "))
}
