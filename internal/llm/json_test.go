package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestExtractJSONBareObject(t *testing.T) {
	raw, err := ExtractJSON(`{"s":"ok"}`)
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"s":"ok"}` {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONBareArray(t *testing.T) {
	raw, err := ExtractJSON(`[1,2]`)
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `[1,2]` {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONFenced(t *testing.T) {
	raw, err := ExtractJSON("```json\n{\"a\":1}\n```")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"a":1}` {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONProseWrapped(t *testing.T) {
	raw, err := ExtractJSON("Here you go:\n{\"k\":true}\nThanks.")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"k":true}` {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONStripsThinkBlock(t *testing.T) {
	raw, err := ExtractJSON("<think>reasoning {not json}</think>\n{\"ok\":true}")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"ok":true}` {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONBracesInsideString(t *testing.T) {
	in := `{"s":"a}b"}`
	raw, err := ExtractJSON(in)
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != in {
		t.Errorf("got %s, want %s (naive brace counter fails this)", raw, in)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["s"] != "a}b" {
		t.Errorf("s = %q", got["s"])
	}
}

func TestExtractJSONNestedObjectWithBracesInStrings(t *testing.T) {
	in := `{"outer":{"s":"a}b{c"},"n":1}`
	raw, err := ExtractJSON("prefix " + in + " trailing")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != in {
		t.Errorf("got %s, want %s", raw, in)
	}
}

func TestExtractJSONEscapedQuotes(t *testing.T) {
	in := `{"s":"say \"}\""}`
	raw, err := ExtractJSON(in)
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != in {
		t.Errorf("got %s", raw)
	}
}

func TestExtractJSONNoJSON(t *testing.T) {
	_, err := ExtractJSON("no structured data here")
	if err == nil {
		t.Fatal("expected error")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
}

func TestExtractJSONTruncated(t *testing.T) {
	_, err := ExtractJSON(`{"a":1`)
	if err == nil {
		t.Fatal("expected error for truncated JSON")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
	if se.Path != "$" {
		t.Errorf("Path = %q, want $", se.Path)
	}
}

func TestExtractJSONSkipsInvalidLeadingBraceInProse(t *testing.T) {
	raw, err := ExtractJSON("looking at foo { bar }\n```json\n{\"a\":1}\n```")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"a":1}` {
		t.Errorf("got %s, want {\"a\":1}", raw)
	}
}

func TestExtractJSONSkipsIncompleteBraceThenObject(t *testing.T) {
	raw, err := ExtractJSON("the block { is incomplete\n{\"a\":1}")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"a":1}` {
		t.Errorf("got %s, want {\"a\":1}", raw)
	}
}

func TestExtractJSONFirstOfTwoAdjacentObjects(t *testing.T) {
	raw, err := ExtractJSON(`{"a":1}{"b":2}`)
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if string(raw) != `{"a":1}` {
		t.Errorf("got %s, want first object only", raw)
	}
}

func TestExtractJSONUnbalancedStillFailsClosed(t *testing.T) {
	_, err := ExtractJSON(`{"a":1`)
	if err == nil {
		t.Fatal("expected error for unbalanced input")
	}
	var se *SchemaError
	if !errors.As(err, &se) {
		t.Fatalf("err %T %v, want *SchemaError", err, err)
	}
}

func TestDecodeTyped(t *testing.T) {
	got, err := Decode[struct {
		Title string `json:"title"`
	}](`Result: {"title":"leak"}`)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Title != "leak" {
		t.Errorf("Title = %q", got.Title)
	}
}

func TestExtractJSONFencedThenProse(t *testing.T) {
	raw, err := ExtractJSON("```\n[{\"x\":1}]\n```\nand done")
	if err != nil {
		t.Fatalf("ExtractJSON: %v", err)
	}
	if !bytes.Equal(raw, []byte(`[{"x":1}]`)) {
		t.Errorf("got %s", raw)
	}
}
