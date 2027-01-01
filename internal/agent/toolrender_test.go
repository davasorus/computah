package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolCallDisplay(t *testing.T) {
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	tests := []struct {
		tool string
		args string
		want string
	}{
		{"read_file", mustJSON(t, map[string]any{"path": curRoot + "/a.go", "offset": 2, "limit": 3}), "a.go:2 (+3 lines)"},
		{"write_file", `{"path":"x.go","content":"abc"}`, "x.go (3 bytes)"},
		{"edit_file", `{"path":"x.go","old_str":"a","new_str":"b","replace_all":true}`, "x.go (all occurrences)"},
		{"list_dir", `{}`, "."},
		{"tree", `{"depth":2}`, ". (depth 2)"},
		{"search_files", mustJSON(t, map[string]any{"pattern": "foo", "path": curRoot}), `"foo" in ` + curRoot},
		{"glob", `{"pattern":"*.go"}`, `"*.go"`},
		{"run_command", `{"command":"go test ./..."}`, "go test ./..."},
		{"fetch_url", `{"url":"https://example.com"}`, "https://example.com"},
		{"spawn_task", `{"task":"review it","role":"reviewer"}`, "[reviewer] review it"},
		{"code_search", `{"query":"find callers"}`, `"find callers"`},
		{"update_todos", `{"todos":[{"text":"one","done":true},{"text":"two","done":false}]}`, "1/2 done · next: two"},
		{"unknown", `{"b":2,"a":1}`, `{"b":2,"a":1}`},
		{"read_file", `not json`, "not json"},
		{"write_file", `{"path":"x"}`, "x (0 bytes)"},
		{"read_file", mustJSON(t, map[string]any{"path": curRoot}), curRoot},
		{"read_file", `{"path":"../outside"}`, "../outside"},
		{"run_command", `{"command":"line one\nline two"}`, "line one line two"},
	}
	for _, tc := range tests {
		t.Run(tc.tool+"/"+tc.args, func(t *testing.T) {
			if got := toolCallDisplay(tc.tool, tc.args); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestToolCallDisplayCompactsJSONAndTruncates(t *testing.T) {
	long := strings.Repeat("x", 200)
	got := toolCallDisplay("run_command", `{"command":"`+long+`"}`)
	if !strings.Contains(got, "...") || !strings.Contains(got, "200 chars") {
		t.Fatalf("long display = %q", got)
	}
	got = toolCallDisplay("unknown", "{\n  \"b\": 2,\n  \"a\": 1\n}")
	if got != `{"b":2,"a":1}` {
		t.Fatalf("compacted display = %q", got)
	}
}

func TestToolCallDisplayTruncatesAtRuneBoundary(t *testing.T) {
	long := strings.Repeat("é", 200)
	got := toolCallDisplay("run_command", `{"command":"`+long+`"}`)
	if !utf8.ValidString(got) {
		t.Fatalf("tool display is not valid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "... (200 chars)") {
		t.Fatalf("tool display suffix = %q", got)
	}
	prefix := strings.TrimSuffix(got, "... (200 chars)")
	if count := utf8.RuneCountInString(prefix); count != 160 {
		t.Fatalf("tool display has %d runes before suffix, want 160", count)
	}
}
