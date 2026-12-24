package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// toolCallDisplay renders tool arguments for the user without changing the
// arguments sent to the model. It focuses on the field that identifies the
// work: a path, command, query, URL, or task. Unknown tools fall back to
// compact JSON, and malformed arguments fall back to a bounded raw preview.
func toolCallDisplay(tool, argsJSON string) string {
	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return preview(argsJSON)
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
	return preview(out)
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

func displayPath(path string) string {
	if path == "" || curRoot == "" {
		return path
	}
	rel, err := filepath.Rel(curRoot, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return rel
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
