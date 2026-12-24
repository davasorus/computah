package agent

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSessionNegativeTail(t *testing.T) {
	path := writeSession(t, []Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
	})
	for _, tail := range []int{-1, math.MinInt} {
		msgs, err := loadSession(path, tail)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 0 {
			t.Fatalf("tail %d returned %d messages, want 0", tail, len(msgs))
		}
	}
}

// FuzzLoadSessionDoesNotPanic feeds arbitrary JSONL transcripts through the
// production session loader. The tail covers the full integer range to catch
// slicing and trimming edge cases.
func FuzzLoadSessionDoesNotPanic(f *testing.F) {
	seeds := []struct {
		data string
		tail int
	}{
		{"", 30},
		{`{"role":"system","content":"rules"}` + "\n" + `{"role":"user","content":"hello"}` + "\n", 30},
		{`{"role":"user","content":"hello"}` + "\n" + `{"role":"assistant","content":"hi"}`, 1},
		{`{"role":"user","content":"run"}` + "\n" + `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"read_file","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"glob","arguments":"{}"}}]}` + "\n" + `{"role":"tool","tool_call_id":"a","content":"result"}` + "\n", 100},
		{`{"role":"tool","tool_call_id":"a","content":"orphan"}` + "\n", 100},
		{`{"role":"user","content":"truncated"}` + "\n" + `{"role":"assistant"`, 30},
		{"\x00\xff\n", 30},
	}
	for _, seed := range seeds {
		f.Add(seed.data, seed.tail)
	}
	f.Fuzz(func(t *testing.T, data string, tail int) {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		msgs, err := loadSession(path, tail)
		if err != nil {
			t.Fatal(err)
		}
		wantLimit := tail
		if wantLimit < 0 {
			wantLimit = 0
		}
		if len(msgs) > wantLimit {
			t.Fatalf("loaded %d messages with tail %d", len(msgs), tail)
		}
		for i, msg := range msgs {
			if msg.Role == "system" {
				t.Fatalf("message %d retained system role", i)
			}
		}
		if len(msgs) > 0 && msgs[0].Role == "tool" {
			t.Fatal("loaded transcript starts with an orphaned tool result")
		}
	})
}
