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
