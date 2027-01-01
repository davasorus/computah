// Package toolrender formats tool calls and results for the transcript.
// It contains presentation logic only. Callers provide path shortening and
// output truncation so the package has no runtime or session dependency.
package toolrender

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// CallOptions supplies the agent's display conventions to tool formatting.
type CallOptions struct {
	DisplayPath func(string) string
	Truncate    func(string) string
}

// Call formats a tool call for display without changing the model's arguments.
func Call(tool, argsJSON string, opts CallOptions) string {
	displayPath := opts.DisplayPath
	if displayPath == nil {
		displayPath = func(path string) string { return path }
	}
	truncate := opts.Truncate
	if truncate == nil {
		truncate = func(s string) string { return s }
	}

	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return truncate(argsJSON)
	}
	field := func(name string) string {
		s, _ := args[name].(string)
		return strings.TrimSpace(s)
	}
	raw := func(name string) string {
		s, _ := args[name].(string)
		return s
	}
	path := func() string { return displayPath(field("path")) }

	var out string
	switch tool {
	case "read_file":
		out = path()
		if offset := intArg(args, "offset"); offset > 0 {
			out += fmt.Sprintf(":%d", offset)
			if limit := intArg(args, "limit"); limit > 0 {
				out += fmt.Sprintf(" (+%d lines)", limit)
			}
		}
	case "write_file":
		out = path()
		if out != "" {
			out += fmt.Sprintf(" (%d bytes)", len(raw("content")))
		}
	case "edit_file":
		out = path()
		if boolArg(args, "replace_all") {
			out += " (all occurrences)"
		}
	case "list_dir", "tree":
		out = path()
		if out == "" {
			out = "."
		}
		if tool == "tree" {
			if depth := intArg(args, "depth"); depth > 0 {
				out += fmt.Sprintf(" (depth %d)", depth)
			}
		}
	case "search_files":
		out = quote(field("pattern"))
		if p := path(); p != "" {
			out += " in " + p
		}
	case "glob":
		out = quote(field("pattern"))
		if p := path(); p != "" {
			out += " in " + p
		}
	case "run_command":
		out = field("command")
	case "fetch_url":
		out = field("url")
	case "spawn_task":
		out = field("task")
		if role := field("role"); role != "" {
			out = "[" + role + "] " + out
		}
	case "code_search":
		out = quote(field("query"))
	case "update_todos":
		out = summarizeTodos(args["todos"])
	default:
		out = compactJSON(argsJSON)
	}
	if out == "" {
		out = compactJSON(argsJSON)
	}
	// A terminal event is one transcript line. Preserve the model's args
	// verbatim, but fold display-only line breaks so commands and task text
	// cannot corrupt the surrounding UI.
	out = strings.ReplaceAll(out, "\r\n", " ")
	out = strings.ReplaceAll(out, "\r", " ")
	out = strings.ReplaceAll(out, "\n", " ")
	return truncate(out)
}

func intArg(args map[string]any, name string) int {
	switch v := args[name].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func boolArg(args map[string]any, name string) bool {
	v, _ := args[name].(bool)
	return v
}

func quote(s string) string {
	if s == "" {
		return ""
	}
	return "\"" + s + "\""
}

func compactJSON(s string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(s)); err != nil {
		return s
	}
	return buf.String()
}

func summarizeTodos(v any) string {
	items, ok := v.([]any)
	if !ok || len(items) == 0 {
		return ""
	}
	done := 0
	next := ""
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if d, _ := m["done"].(bool); d {
			done++
			continue
		}
		if next == "" {
			next, _ = m["text"].(string)
		}
	}
	summary := fmt.Sprintf("%d/%d done", done, len(items))
	if next != "" {
		summary += " · next: " + next
	}
	return summary
}
