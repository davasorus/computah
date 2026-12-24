package agent

import (
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func TestSummarizeToolResult(t *testing.T) {
	tests := []struct {
		tool   string
		result string
		want   string
	}{
		{"read_file", "", ""},
		{"read_file", "one\n", "read 1 line"},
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
			if got := summarizeToolResult(tc.tool, tc.result); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExecuteEmitsToolDoneSummary(t *testing.T) {
	oldBus := bus
	var events []Event
	unsub := core.Bus.Subscribe(SubscriberFunc(func(e Event) { events = append(events, e) }))
	t.Cleanup(func() {
		unsub()
		bus = oldBus
	})

	sb := &Sandbox{Root: t.TempDir()}
	result := sb.Execute("read_file", map[string]any{"path": "does-not-exist"})
	if result == "" {
		t.Fatal("empty result")
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	if events[0].Kind != EvToolDone || events[0].Text != summarizeToolResult("read_file", result) {
		t.Fatalf("event = %+v", events[0])
	}
}
