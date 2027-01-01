package toolrender

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCall(t *testing.T) {
	root := "/workspace"
	opts := CallOptions{
		DisplayPath: func(path string) string {
			if path == root+"/a.go" {
				return "a.go"
			}
			return path
		},
	}
	tests := []struct {
		tool string
		args string
		want string
	}{
		{"read_file", `{"path":"/workspace/a.go","offset":2,"limit":3}`, "a.go:2 (+3 lines)"},
		{"write_file", `{"path":"x.go","content":"abc"}`, "x.go (3 bytes)"},
		{"edit_file", `{"path":"x.go","old_str":"a","new_str":"b","replace_all":true}`, "x.go (all occurrences)"},
		{"list_dir", `{}`, "."},
		{"tree", `{"depth":2}`, ". (depth 2)"},
		{"search_files", `{"pattern":"foo","path":"/workspace"}`, `"foo" in /workspace`},
		{"glob", `{"pattern":"*.go"}`, `"*.go"`},
		{"run_command", `{"command":"go test ./..."}`, "go test ./..."},
		{"fetch_url", `{"url":"https://example.com"}`, "https://example.com"},
		{"spawn_task", `{"task":"review it","role":"reviewer"}`, "[reviewer] review it"},
		{"code_search", `{"query":"find callers"}`, `"find callers"`},
		{"update_todos", `{"todos":[{"text":"one","done":true},{"text":"two","done":false}]}`, "1/2 done · next: two"},
		{"unknown", "{\n  \"b\": 2,\n  \"a\": 1\n}", `{"b":2,"a":1}`},
		{"read_file", `not json`, "not json"},
		{"write_file", `{"path":"x"}`, "x (0 bytes)"},
		{"read_file", `{"path":"../outside"}`, "../outside"},
		{"run_command", `{"command":"line one\nline two"}`, "line one line two"},
	}
	for _, tc := range tests {
		t.Run(tc.tool+"/"+tc.want, func(t *testing.T) {
			if got := Call(tc.tool, tc.args, opts); got != tc.want {
				t.Fatalf("Call() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCallTruncates(t *testing.T) {
	truncate := func(s string) string {
		if len(s) > 10 {
			return s[:10] + "..."
		}
		return s
	}
	if got := Call("run_command", `{"command":"abcdefghijkl"}`, CallOptions{Truncate: truncate}); got != "abcdefghij..." {
		t.Fatalf("Call() = %q", got)
	}
	if got := Call("unknown", "not json", CallOptions{Truncate: truncate}); got != "not json" {
		t.Fatalf("malformed fallback = %q", got)
	}
}

func TestCallDefaultsPreserveInput(t *testing.T) {
	if got := Call("read_file", `{"path":"a.go"}`, CallOptions{}); got != "a.go" {
		t.Fatalf("Call() = %q", got)
	}
}

func TestResult(t *testing.T) {
	tests := []struct {
		tool   string
		result string
		want   string
	}{
		{"read_file", "", ""},
		{"read_file", "one\n", "read 1 line"},
		{"read_file", "one\ntwo\n", "read 2 lines"},
		{"list_dir", "one\n", "1 entry"},
		{"glob", "a.go\n", "1 file"},
		{"search_files", "a.go:1: x\n", "1 match"},
		{"read_file", "\n\n", ""},
		{"read_file", "(lines 2-4 of 9)\na\nb", "(lines 2-4 of 9)"},
		{"list_dir", "(empty directory)", "(empty directory)"},
		{"list_dir", "a\n\nb/\n", "2 entries"},
		{"glob", "(no files match)", "(no files match)"},
		{"glob", "a.go\nb.go\n...[match limit reached; narrow the pattern or path]\n", "2 files"},
		{"search_files", "(no matches)", "(no matches)"},
		{"search_files", "a.go:1: x\n...[match limit reached; narrow the pattern or path]\n", "1 match"},
		{"tree", "root\n└── a.go\n", "2 entries"},
		{"code_search", "first line\nsecond line", "first line"},
		{"write_file", "OK: wrote 3 bytes", ""},
		{"read_file", "ERROR: missing", "ERROR: missing"},
		{"read_file", "ERROR: first line\nsecond", "ERROR: first line"},
	}
	for _, tc := range tests {
		t.Run(tc.tool+"/"+tc.want, func(t *testing.T) {
			if got := Result(tc.tool, tc.result); got != tc.want {
				t.Fatalf("Result() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResultTruncatesProse(t *testing.T) {
	long := strings.Repeat("x", 200)
	got := Result("code_search", long)
	if len(got) != len("…")+140 {
		t.Fatalf("long result summary has %d bytes, want %d", len(got), len("…")+140)
	}
	if got := Result("list_dir", "a\nb\n"); got != "2 entries" {
		t.Fatalf("list result = %q", got)
	}
	if got := Result("read_file", "ERROR: broken\nsecond"); !strings.HasPrefix(got, "ERROR") {
		t.Fatalf("error result = %q", got)
	}
}

func TestResultTruncatesAtRuneBoundary(t *testing.T) {
	long := strings.Repeat("界", 200)
	got := Result("code_search", long)
	if !utf8.ValidString(got) {
		t.Fatalf("result summary is not valid UTF-8: %q", got)
	}
	if count := utf8.RuneCountInString(got); count != 141 {
		t.Fatalf("result summary has %d runes, want 140 plus ellipsis", count)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("result summary lacks ellipsis: %q", got)
	}
}
