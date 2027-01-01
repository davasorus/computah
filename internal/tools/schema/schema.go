// Package schema normalizes the JSON Schema payloads sent to model servers.
// It has no agent, runtime, session, or frontend dependencies.
package schema

// Definition builds an OpenAI-compatible function tool definition. Nil
// properties and required lists serialize as empty objects/arrays, never
// null, because strict servers reject null schema fields.
func Definition(name, desc string, props map[string]any, required []string) map[string]any {
	if required == nil {
		required = []string{}
	}
	if props == nil {
		props = map[string]any{}
	}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": desc,
			"parameters": map[string]any{
				"type":       "object",
				"properties": props,
				"required":   required,
			},
		},
	}
}

// Sanitize normalizes an MCP-supplied JSON Schema for strict server-side
// validators (LM Studio rejects tools/list payloads where required is null
// rather than an array, or properties is absent). MCP servers and the SDK
// legitimately omit these, so we fill them in: an object schema always gets
// a properties object and a required array. It returns a shallow copy so the
// source schema is untouched.
func Sanitize(s map[string]any) map[string]any {
	// Bound the input size before using it as a capacity hint. We intentionally
	// avoid arithmetic on n (for example n+2) so size computation cannot
	// overflow in allocation-related expressions.
	const maxSchemaKeys = 1 << 20
	var out map[string]any
	if n := len(s); n <= maxSchemaKeys {
		out = make(map[string]any, n)
	} else {
		out = make(map[string]any)
	}
	for k, v := range s {
		out[k] = v
	}
	if out["type"] == nil {
		out["type"] = "object"
	}
	if out["type"] == "object" {
		if _, ok := out["properties"].(map[string]any); !ok {
			out["properties"] = map[string]any{}
		}
		// required must be an array — never null/absent for strict validators.
		switch out["required"].(type) {
		case []any, []string:
			// already an array; leave it
		default:
			out["required"] = []string{}
		}
	}
	return out
}
