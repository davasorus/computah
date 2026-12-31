// Package tools contains stateless helpers shared by tool implementations.
// Runtime state, session state, approvals, and handlers belong to the caller.
package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const (
	resultLimit = 100 * 1024
	resultNote  = "\n...[tool result truncated at 100KB]"
)

// DecodeArguments decodes a complete JSON object supplied for a tool call.
// It returns a model-facing error that asks for a corrected call.
func DecodeArguments(name, raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("ERROR: %s arguments are not valid JSON: empty arguments. Re-send the tool call with a complete JSON object", name)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
		return nil, fmt.Errorf("ERROR: %s arguments are not valid JSON: %v. Re-send the tool call with a complete JSON object", name, err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

// ValidateRequired returns a model-facing refusal when a required argument is
// absent. RawSchema covers tools that supply their own JSON Schema.
func ValidateRequired(name string, required []string, rawSchema, args map[string]any) string {
	for _, key := range required {
		if _, ok := args[key]; !ok {
			return missingArgument(name, key)
		}
	}
	if rawSchema == nil {
		return ""
	}
	rawRequired, _ := rawSchema["required"].([]string)
	if rawRequired == nil {
		if values, ok := rawSchema["required"].([]any); ok {
			for _, value := range values {
				if key, ok := value.(string); ok {
					rawRequired = append(rawRequired, key)
				}
			}
		}
	}
	for _, key := range rawRequired {
		if _, ok := args[key]; !ok {
			return missingArgument(name, key)
		}
	}
	return ""
}

func missingArgument(tool, key string) string {
	return "ERROR: " + tool + " missing required argument " + strconv.Quote(key) + " (requires parameter)"
}

// CapResult bounds the text returned by any tool. Individual tools may use a
// smaller limit, but no built-in or MCP result can flood the context.
func CapResult(s string) string {
	if len(s) <= resultLimit {
		return s
	}
	return s[:resultLimit] + resultNote
}
