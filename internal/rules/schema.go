package rules

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gitlab.local/tools/codereview/internal/model"
)

var unsupportedSchemaKeywords = []string{
	"$ref", "$defs", "definitions",
	"oneOf", "anyOf", "allOf", "not",
	"if", "then", "else",
	"pattern", "format", "const",
	"minLength", "maxLength",
	"minItems", "uniqueItems",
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

func clipSeverityEnum(schema json.RawMessage, cap model.Severity) (json.RawMessage, error) {
	var root map[string]any
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}
	props, _ := root["properties"].(map[string]any)
	findings, _ := props["findings"].(map[string]any)
	items, _ := findings["items"].(map[string]any)
	itemProps, _ := items["properties"].(map[string]any)
	sev, _ := itemProps["severity"].(map[string]any)
	if sev == nil {
		return schema, nil
	}
	sev["enum"] = severityEnumUpTo(cap)
	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("marshal schema: %w", err)
	}
	return out, nil
}

func severityEnumUpTo(cap model.Severity) []any {
	all := []model.Severity{
		model.SeverityInfo,
		model.SeverityMinor,
		model.SeverityMajor,
		model.SeverityCritical,
		model.SeverityBlocker,
	}
	out := make([]any, 0, len(all))
	for _, s := range all {
		if s.Rank() <= cap.Rank() {
			out = append(out, string(s))
		}
	}
	return out
}
