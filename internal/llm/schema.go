package llm

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

func Validate(schema, instance json.RawMessage) error {
	var sch any
	if err := json.Unmarshal(schema, &sch); err != nil {
		return fmt.Errorf("llm: schema: %w", err)
	}
	var inst any
	if err := json.Unmarshal(instance, &inst); err != nil {
		return fmt.Errorf("llm: parse instance: %w", err)
	}
	return validateValue("$", sch, inst)
}

// DropUnknownEnumItems removes array values that are not in the schema
// enum for that array's items, then re-encodes the instance. A single
// unknown name in an otherwise valid classes array must not fail the
// whole object.
func DropUnknownEnumItems(schema, instance json.RawMessage) (json.RawMessage, error) {
	var sch any
	if err := json.Unmarshal(schema, &sch); err != nil {
		return nil, fmt.Errorf("llm: schema: %w", err)
	}
	var inst any
	if err := json.Unmarshal(instance, &inst); err != nil {
		return nil, fmt.Errorf("llm: parse instance: %w", err)
	}
	dropped := dropUnknownEnums(sch, inst)
	out, err := json.Marshal(dropped)
	if err != nil {
		return nil, fmt.Errorf("llm: reencode: %w", err)
	}
	return out, nil
}

func dropUnknownEnums(schema, inst any) any {
	sch, ok := schema.(map[string]any)
	if !ok {
		return inst
	}
	switch inst := inst.(type) {
	case []any:
		items, hasItems := sch["items"]
		itemSch, _ := items.(map[string]any)
		enum, hasEnum := itemSch["enum"].([]any)
		if hasItems && hasEnum {
			filtered := make([]any, 0, len(inst))
			for _, v := range inst {
				if enumContains(enum, v) {
					filtered = append(filtered, dropUnknownEnums(items, v))
				}
			}
			return filtered
		}
		if hasItems {
			out := make([]any, 0, len(inst))
			for _, v := range inst {
				out = append(out, dropUnknownEnums(items, v))
			}
			return out
		}
		return inst
	case map[string]any:
		props, _ := sch["properties"].(map[string]any)
		out := make(map[string]any, len(inst))
		for k, v := range inst {
			if sub, ok := props[k]; ok {
				out[k] = dropUnknownEnums(sub, v)
			} else {
				out[k] = v
			}
		}
		return out
	default:
		return inst
	}
}

func PrepareSchema(in json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(in, &v); err != nil {
		return nil, fmt.Errorf("llm: schema: %w", err)
	}
	closeObjects(v)
	out, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("llm: schema: %w", err)
	}
	return out, nil
}

func closeObjects(v any) {
	switch n := v.(type) {
	case map[string]any:
		_, hasProps := n["properties"]
		t, _ := n["type"].(string)
		if t == "object" || hasProps {
			n["additionalProperties"] = false
		}
		if props, ok := n["properties"].(map[string]any); ok {
			for _, sub := range props {
				closeObjects(sub)
			}
		}
		if items, ok := n["items"]; ok {
			closeObjects(items)
		}
	case []any:
		for _, sub := range n {
			closeObjects(sub)
		}
	}
}

func validateValue(path string, schema, inst any) error {
	sch, ok := schema.(map[string]any)
	if !ok {
		return &SchemaError{Path: path, Detail: "schema must be an object"}
	}
	if types, ok := typeList(sch["type"]); ok {
		if !matchesType(types, inst) {
			return &SchemaError{Path: path, Detail: fmt.Sprintf("want type %s, got %s", strings.Join(types, "|"), jsonType(inst))}
		}
	}
	if enum, ok := sch["enum"].([]any); ok {
		if !enumContains(enum, inst) {
			return &SchemaError{Path: path, Detail: "value not in enum"}
		}
	}
	if err := validateNumericBounds(path, sch, inst); err != nil {
		return err
	}
	switch inst := inst.(type) {
	case map[string]any:
		return validateObject(path, sch, inst)
	case []any:
		return validateArray(path, sch, inst)
	default:
		return nil
	}
}

// minimum and maximum are inclusive, matching JSON Schema. The same
// keywords are sent to vLLM and enforced after parse.
func validateNumericBounds(path string, sch map[string]any, inst any) error {
	n, ok := asFloat(inst)
	if !ok {
		return nil
	}
	if min, ok := asFloat(sch["minimum"]); ok {
		if n < min {
			return &SchemaError{Path: path, Detail: fmt.Sprintf("below minimum %v", min)}
		}
	}
	if max, ok := asFloat(sch["maximum"]); ok {
		if n > max {
			return &SchemaError{Path: path, Detail: fmt.Sprintf("above maximum %v", max)}
		}
	}
	return nil
}

func validateObject(path string, sch map[string]any, inst map[string]any) error {
	props, _ := sch["properties"].(map[string]any)
	if req, ok := sch["required"].([]any); ok {
		for _, r := range req {
			name, _ := r.(string)
			if name == "" {
				continue
			}
			if _, ok := inst[name]; !ok {
				return &SchemaError{Path: joinPath(path, name), Detail: "required property missing"}
			}
		}
	}
	if add, ok := sch["additionalProperties"].(bool); ok && !add {
		for k := range inst {
			if _, ok := props[k]; !ok {
				return &SchemaError{Path: joinPath(path, k), Detail: "additional property not allowed"}
			}
		}
	}
	for k, sub := range props {
		v, ok := inst[k]
		if !ok {
			continue
		}
		if err := validateValue(joinPath(path, k), sub, v); err != nil {
			return err
		}
	}
	return nil
}

func validateArray(path string, sch map[string]any, inst []any) error {
	if maxItems, ok := schemaNonNegInt(sch["maxItems"]); ok {
		if len(inst) > maxItems {
			return &SchemaError{Path: path, Detail: fmt.Sprintf("array longer than maxItems %d", maxItems)}
		}
	}
	items, ok := sch["items"]
	if !ok {
		return nil
	}
	for i, v := range inst {
		if err := validateValue(fmt.Sprintf("%s[%d]", path, i), items, v); err != nil {
			return err
		}
	}
	return nil
}

func schemaNonNegInt(v any) (int, bool) {
	f, ok := asFloat(v)
	if !ok {
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f != math.Trunc(f) || f > float64(math.MaxInt32) {
		return 0, false
	}
	return int(f), true
}

func typeList(v any) ([]string, bool) {
	switch t := v.(type) {
	case string:
		if t == "" {
			return nil, false
		}
		return []string{t}, true
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			s, _ := x.(string)
			if s != "" {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	default:
		return nil, false
	}
}

func matchesType(types []string, inst any) bool {
	got := jsonType(inst)
	for _, t := range types {
		if t == got {
			return true
		}
		if t == "number" && got == "integer" {
			return true
		}
		if t == "integer" && got == "integer" {
			return true
		}
	}
	return false
}

func jsonType(v any) string {
	switch n := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && n == math.Trunc(n) {
			return "integer"
		}
		return "number"
	case json.Number:
		if i, err := n.Int64(); err == nil {
			_ = i
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func enumContains(enum []any, inst any) bool {
	for _, e := range enum {
		if jsonEqual(e, inst) {
			return true
		}
	}
	return false
}

func jsonEqual(a, b any) bool {
	if af, ok := asFloat(a); ok {
		if bf, ok := asFloat(b); ok {
			return af == bf
		}
	}
	ra, err := json.Marshal(a)
	if err != nil {
		return false
	}
	rb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ra) == string(rb)
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func joinPath(base, name string) string {
	if base == "" || base == "$" {
		return "$." + name
	}
	return base + "." + name
}
