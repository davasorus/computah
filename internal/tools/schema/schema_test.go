package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	// The exact failure: MCP tool with required=nil must become [].
	got := Sanitize(map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}})
	if _, ok := got["required"].([]string); !ok {
		t.Fatalf("nil required must become an array: %#v", got["required"])
	}
	// Missing type -> object; missing properties -> empty object.
	got = Sanitize(map[string]any{})
	if got["type"] != "object" {
		t.Fatal("absent type must default to object")
	}
	if _, ok := got["properties"].(map[string]any); !ok {
		t.Fatal("object schema must get a properties object")
	}
	if _, ok := got["required"].([]string); !ok {
		t.Fatal("object schema must get a required array")
	}
	// Existing required array preserved.
	got = Sanitize(map[string]any{"type": "object", "required": []any{"path"}})
	if arr, ok := got["required"].([]any); !ok || len(arr) != 1 {
		t.Fatalf("existing required array must survive: %#v", got["required"])
	}
	// Source map not mutated.
	src := map[string]any{"type": "object"}
	_ = Sanitize(src)
	if _, exists := src["required"]; exists {
		t.Fatal("Sanitize must not mutate the source schema")
	}
}

func TestDefinitionNeverNullRequired(t *testing.T) {
	def := Definition("go_diagnostics", "desc", map[string]any{"path": map[string]any{"type": "string"}}, nil)
	data, _ := json.Marshal(def)
	if strings.Contains(string(data), `"required":null`) {
		t.Fatalf("nil required must serialize as [], got: %s", data)
	}
	def = Definition("x", "d", nil, nil)
	data, _ = json.Marshal(def)
	if strings.Contains(string(data), `"required":null`) || strings.Contains(string(data), `"properties":null`) {
		t.Fatalf("nil props/required must both serialize as non-null: %s", data)
	}
}
