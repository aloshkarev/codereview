package llm

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sampleSchema() Schema {
	return Schema{
		Name: "sample_finding",
		JSON: json.RawMessage(`{
			"type":"object",
			"properties":{
				"title":{"type":"string"},
				"confidence":{"type":"number"},
				"evidence":{
					"type":"array",
					"items":{
						"type":"object",
						"properties":{
							"path":{"type":"string"},
							"snippet":{"type":"string"}
						},
						"required":["path","snippet"]
					}
				}
			},
			"required":["title","confidence"]
		}`),
	}
}

func TestValidateAcceptsMatchingObject(t *testing.T) {
	raw := json.RawMessage(`{"title":"x","confidence":0.5,"evidence":[{"path":"a.c","snippet":"foo"}]}`)
	if err := Validate(sampleSchema().JSON, raw); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejectsMissingRequired(t *testing.T) {
	raw := json.RawMessage(`{"title":"x"}`)
	err := Validate(sampleSchema().JSON, raw)
	if err == nil {
		t.Fatal("expected schema error")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("error type %T (%v), want *SchemaError", err, err)
	}
	if se.Path == "" && se.Detail == "" {
		t.Fatalf("SchemaError must name the problem: %+v", se)
	}
}

func TestValidateRejectsWrongType(t *testing.T) {
	raw := json.RawMessage(`{"title":1,"confidence":0.5}`)
	err := Validate(sampleSchema().JSON, raw)
	if err == nil {
		t.Fatal("expected schema error")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("error type %T (%v), want *SchemaError", err, err)
	}
}

func TestValidateRejectsNestedArrayItemType(t *testing.T) {
	raw := json.RawMessage(`{"title":"x","confidence":0.5,"evidence":[{"path":1,"snippet":"foo"}]}`)
	err := Validate(sampleSchema().JSON, raw)
	if err == nil {
		t.Fatal("expected schema error")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("error type %T (%v), want *SchemaError", err, err)
	}
	if !strings.Contains(se.Path, "evidence") {
		t.Errorf("Path = %q, want evidence in the path", se.Path)
	}
}

func TestValidateRejectsAdditionalPropertiesWhenFalse(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}`)
	err := Validate(schema, json.RawMessage(`{"a":"x","extra":1}`))
	if err == nil {
		t.Fatal("expected schema error")
	}
}

func TestValidateEnum(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"sev":{"type":"string","enum":["minor","major"]}},"required":["sev"]}`)
	if err := Validate(schema, json.RawMessage(`{"sev":"major"}`)); err != nil {
		t.Fatalf("valid enum: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`{"sev":"blocker"}`)); err == nil {
		t.Fatal("expected enum rejection")
	}
}

func TestValidateIntegerVsNumber(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}`)
	if err := Validate(schema, json.RawMessage(`{"n":3}`)); err != nil {
		t.Fatalf("integer 3: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`{"n":3.5}`)); err == nil {
		t.Fatal("expected integer rejection of 3.5")
	}
}

func TestValidateTypeUnionNull(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"s":{"type":["string","null"]}},"required":["s"]}`)
	if err := Validate(schema, json.RawMessage(`{"s":null}`)); err != nil {
		t.Fatalf("null member of union: %v", err)
	}
}

func TestValidateMinimumMaximumAcceptAndReject(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"confidence":{"type":"number","minimum":0,"maximum":1}},"required":["confidence"]}`)
	for _, raw := range []string{
		`{"confidence":0}`,
		`{"confidence":0.8}`,
		`{"confidence":1}`,
		`{"confidence":0.0}`,
		`{"confidence":1.0}`,
	} {
		if err := Validate(schema, json.RawMessage(raw)); err != nil {
			t.Errorf("accept %s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"confidence":7}`,
		`{"confidence":-1}`,
		`{"confidence":1.5}`,
		`{"confidence":-0.01}`,
		`{"confidence":1.0001}`,
	} {
		if err := Validate(schema, json.RawMessage(raw)); err == nil {
			t.Errorf("expected rejection of %s", raw)
		}
	}
}

func TestValidateMaxItemsAcceptAndReject(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"findings":{"type":"array","maxItems":2,"items":{"type":"number"}}},"required":["findings"]}`)
	if err := Validate(schema, json.RawMessage(`{"findings":[]}`)); err != nil {
		t.Fatalf("empty array: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`{"findings":[1]}`)); err != nil {
		t.Fatalf("one item: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`{"findings":[1,2]}`)); err != nil {
		t.Fatalf("at cap: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`{"findings":[1,2,3]}`)); err == nil {
		t.Fatal("expected rejection of 3 items with maxItems 2")
	}
}

func TestValidateIgnoresBoundsWhenKeywordsAbsent(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"number"},"xs":{"type":"array","items":{"type":"number"}}},"required":["n","xs"]}`)
	if err := Validate(schema, json.RawMessage(`{"n":7,"xs":[1,2,3,4,5]}`)); err != nil {
		t.Fatalf("unbounded schema should still accept 7 and a long array: %v", err)
	}
}

func TestPrepareSchemaPreservesMinimumMaximumMaxItems(t *testing.T) {
	in := json.RawMessage(`{"type":"object","properties":{"confidence":{"type":"number","minimum":0,"maximum":1},"findings":{"type":"array","maxItems":5,"items":{"type":"object","properties":{"a":{"type":"string"}}}}}}`)
	out, err := PrepareSchema(in)
	if err != nil {
		t.Fatalf("PrepareSchema: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	props := root["properties"].(map[string]any)
	conf := props["confidence"].(map[string]any)
	if conf["minimum"] != float64(0) || conf["maximum"] != float64(1) {
		t.Errorf("confidence bounds = %#v %#v", conf["minimum"], conf["maximum"])
	}
	findings := props["findings"].(map[string]any)
	if findings["maxItems"] != float64(5) {
		t.Errorf("maxItems = %#v, want 5", findings["maxItems"])
	}
}

func TestPrepareSchemaSetsAdditionalPropertiesFalse(t *testing.T) {
	in := json.RawMessage(`{"type":"object","properties":{"inner":{"type":"object","properties":{"a":{"type":"string"}}}}}`)
	out, err := PrepareSchema(in)
	if err != nil {
		t.Fatalf("PrepareSchema: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if root["additionalProperties"] != false {
		t.Errorf("root additionalProperties = %#v, want false", root["additionalProperties"])
	}
	props := root["properties"].(map[string]any)
	inner := props["inner"].(map[string]any)
	if inner["additionalProperties"] != false {
		t.Errorf("inner additionalProperties = %#v, want false", inner["additionalProperties"])
	}
}

func TestDropUnknownEnumItemsKeepsValidClasses(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"classes":{"type":"array","items":{"type":"string","enum":["correctness","error_handling"]}}},"required":["classes"]}`)
	got, err := DropUnknownEnumItems(schema, json.RawMessage(`{"classes":["correctness","error_handling","not_a_class"]}`))
	if err != nil {
		t.Fatalf("DropUnknownEnumItems: %v", err)
	}
	if err := Validate(schema, got); err != nil {
		t.Fatalf("Validate after drop: %v", err)
	}
	var out struct {
		Classes []string `json:"classes"`
	}
	if err := json.Unmarshal(got, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Classes) != 2 || out.Classes[0] != "correctness" || out.Classes[1] != "error_handling" {
		t.Fatalf("classes = %#v, want correctness,error_handling", out.Classes)
	}
}
