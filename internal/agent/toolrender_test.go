package agent

import (
	"strings"
	"testing"
)

func TestToolCallDisplay(t *testing.T) {
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	tests := []struct {
		tool string
		args string
		want string
	}{
		{"read_file", `{"path":"` + curRoot + `/a.go","offset":2,"limit":3}`, "a.go:2 (+3 lines)"},
		{"write_file", `{"path":"x.go","content":"abc"}`, "x.go (3 bytes)"},
		{"edit_file", `{"path":"x.go","old_str":"a","new_str":"b","replace_all":true}`, "x.go (all occurrences)"},
		{"list_dir", `{}`, "."},
		{"tree", `{"depth":2}`, ". (depth 2)"},
		{"search_files", `{"pattern":"foo","path":"` + curRoot + `"}`, `"foo" in ` + curRoot},
		{"glob", `{"pattern":"*.go"}`, `"*.go"`},
		{"run_command", `{"command":"go test ./..."}`, "go test ./..."},
		{"fetch_url", `{"url":"https://example.com"}`, "https://example.com"},
		{"spawn_task", `{"task":"review it","role":"reviewer"}`, "[reviewer] review it"},
		{"code_search", `{"query":"find callers"}`, `"find callers"`},
		{"update_todos", `{"todos":[{"text":"one","done":true},{"text":"two","done":false}]}`, "1/2 done · next: two"},
		{"unknown", `{"b":2,"a":1}`, `{"b":2,"a":1}`},
		{"read_file", `not json`, "not json"},
		{"write_file", `{"path":"x"}`, "x (0 bytes)"},
		{"read_file", `{"path":"` + curRoot + `"}`, curRoot},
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
