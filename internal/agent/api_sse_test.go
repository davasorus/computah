package agent

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// sseToolCallFrame builds one OpenAI-style tool-call delta frame.
func sseToolCallFrame(t *testing.T, index int, id, name, args string) string {
	t.Helper()
	payload := map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index": index,
					"id":    id,
					"type":  "function",
					"function": map[string]any{
						"name":      name,
						"arguments": args,
					},
				}},
			},
		}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(data) + "\n\n"
}

func TestParseSSERejectsInvalidToolCallIndex(t *testing.T) {
	for _, index := range []int{-1, -100, maxSSEToolCalls, maxSSEToolCalls + 1, 1 << 30} {
		stream := sseToolCallFrame(t, index, "", "read_file", `{}`)
		_, _, _, err := parseSSE(strings.NewReader(stream), nil)
		if !errors.Is(err, errStreamMalformed) {
			t.Fatalf("index %d must return errStreamMalformed, got %v", index, err)
		}
	}
}

func TestParseSSEToolCallIndexBoundaries(t *testing.T) {
	// Index 0 and the last permitted index are valid.
	stream := sseToolCallFrame(t, 0, "call_0", "read_file", `{"path":"a"}`) +
		sseToolCallFrame(t, maxSSEToolCalls-1, "call_last", "list_dir", `{}`) +
		"data: [DONE]\n\n"
	msg, _, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != maxSSEToolCalls {
		t.Fatalf("tool call slots = %d, want %d", len(msg.ToolCalls), maxSSEToolCalls)
	}
	if msg.ToolCalls[0].Function.Name != "read_file" ||
		msg.ToolCalls[maxSSEToolCalls-1].Function.Name != "list_dir" {
		t.Fatalf("boundary indexes merged into wrong slots")
	}
}

func TestParseSSEBoundsToolCallArguments(t *testing.T) {
	// Per-call budget.
	big := strings.Repeat("a", maxSSEToolCallArgs+1)
	if _, _, _, err := parseSSE(strings.NewReader(sseToolCallFrame(t, 0, "", "write_file", big)), nil); !errors.Is(err, errStreamMalformed) {
		t.Fatalf("oversized per-call arguments must fail, got %v", err)
	}

	// Total budget across multiple calls.
	chunk := strings.Repeat("b", maxSSEToolCallArgs)
	stream := ""
	for i := 0; i < (maxSSEToolCallArgsAll/maxSSEToolCallArgs)+1; i++ {
		stream += sseToolCallFrame(t, i, "", "write_file", chunk)
	}
	if _, _, _, err := parseSSE(strings.NewReader(stream), nil); !errors.Is(err, errStreamMalformed) {
		t.Fatalf("oversized total arguments must fail, got %v", err)
	}
}

func TestParseSSEBoundsToolName(t *testing.T) {
	name := strings.Repeat("n", 1025)
	if _, _, _, err := parseSSE(strings.NewReader(sseToolCallFrame(t, 0, "", name, "")), nil); !errors.Is(err, errStreamMalformed) {
		t.Fatalf("oversized tool name must fail, got %v", err)
	}
}

func TestMergeSSENameHandlesFragmentStyles(t *testing.T) {
	cases := []struct {
		name  string
		frags []string
		want  string
	}{
		{name: "single", frags: []string{"read_file"}, want: "read_file"},
		{name: "delta fragments", frags: []string{"read", "_", "file"}, want: "read_file"},
		{name: "cumulative prefixes", frags: []string{"read", "read_file", "read_file"}, want: "read_file"},
		{name: "repeated full name", frags: []string{"read_file", "read_file"}, want: "read_file"},
		{name: "empty first", frags: []string{"", "ls", ""}, want: "ls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			for _, frag := range tc.frags {
				got = mergeSSEName(got, frag)
			}
			if got != tc.want {
				t.Fatalf("mergeSSEName(%q) = %q, want %q", tc.frags, got, tc.want)
			}
		})
	}
}

func TestParseSSEMultiLineDataAndComments(t *testing.T) {
	// SSE comments start with ':' and are ignored. Multiple data: lines form
	// one event joined by newlines (JSON whitespace here).
	stream := ": keepalive\r\n" +
		"data: {\"choices\":[{\"delta\":\r\n" +
		"data: {\"content\":\"hello\"}}]}\r\n" +
		"\r\n" +
		": another comment\n" +
		"data: [DONE]\n\n"
	msg, _, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "hello" {
		t.Fatalf("multi-line data content = %q, want hello", msg.Content)
	}
}

func TestParseSSEDoneWithTrailingData(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"before\"}}]}\n\n" +
		"data: [DONE]\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"after\"}}]}\n\n"
	msg, _, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "before" {
		t.Fatalf("content after [DONE] must be ignored, got %q", msg.Content)
	}
}

func TestParseSSEUsageOnlyChunk(t *testing.T) {
	stream := "data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1},\"choices\":[]}\n\n" +
		"data: [DONE]\n\n"
	if _, _, _, err := parseSSE(strings.NewReader(stream), nil); err != nil {
		t.Fatalf("usage chunk must be accepted: %v", err)
	}
}

func TestParseSSEToolCallAssembly(t *testing.T) {
	stream := sseToolCallFrame(t, 0, "call_1", "read", `{"path":`) +
		sseToolCallFrame(t, 0, "", "_file", `"go.mod"}`) +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"
	msg, finish, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if finish != "tool_calls" {
		t.Fatalf("finish = %q", finish)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(msg.ToolCalls))
	}
	tc := msg.ToolCalls[0]
	if tc.ID != "call_1" || tc.Type != "function" {
		t.Fatalf("tool metadata lost: %+v", tc)
	}
	if tc.Function.Name != "read_file" {
		t.Fatalf("name = %q, want read_file", tc.Function.Name)
	}
	if tc.Function.Arguments != `{"path":"go.mod"}` {
		t.Fatalf("arguments = %q", tc.Function.Arguments)
	}
}

func TestParseSSEConcatenatedDataLines(t *testing.T) {
	// Compatibility: some OpenAI-compatible servers omit blank lines between
	// JSON events. The joined event is invalid JSON, so decode each line.
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"two\"}}]}\n\n" +
		"data: [DONE]\n\n"
	msg, _, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "onetwo" {
		t.Fatalf("content = %q, want onetwo", msg.Content)
	}
}

func TestParseSSEStreamsWithoutBlankLines(t *testing.T) {
	// Tokens must arrive before EOF, and a bad line must not drop good ones.
	head := "data: not-json\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n"
	readErr := errors.New("connection lost")
	var got string
	_, _, _, err := parseSSE(io.MultiReader(strings.NewReader(head), iotest.ErrReader(readErr)),
		func(tok string) { got += tok })
	if !errors.Is(err, readErr) {
		t.Fatalf("err = %v, want read error", err)
	}
	if got != "one" {
		t.Fatalf("streamed = %q, want one", got)
	}
}

func TestParseSSESmallReadBoundaries(t *testing.T) {
	// One-byte reads exercise Scanner buffer boundaries across CRLF, unicode,
	// and tool-call fragments.
	stream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think \\u0001\"}}]}\r\n\r\n" +
		sseToolCallFrame(t, 0, "c1", "read", `{"p":`) +
		sseToolCallFrame(t, 0, "", "_file", `"x"}`) +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\r\n\r\n" +
		"data: [DONE]\r\n\r\n"
	msg, finish, _, err := parseSSE(&oneByteReader{s: stream}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if finish != "tool_calls" || len(msg.ToolCalls) != 1 {
		t.Fatalf("finish/tool calls = %q/%d", finish, len(msg.ToolCalls))
	}
	if msg.ToolCalls[0].Function.Name != "read_file" || msg.ToolCalls[0].Function.Arguments != `{"p":"x"}` {
		t.Fatalf("fragmented call = %+v", msg.ToolCalls[0])
	}
}

type oneByteReader struct {
	s string
	i int
}

func (r *oneByteReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	p[0] = r.s[r.i]
	r.i++
	return 1, nil
}

func FuzzParseSSEDoesNotPanic(f *testing.F) {
	for _, seed := range []string{
		"data: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":-1}]}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":999999999}]}}]}\n\n",
		": comment\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\r\n\r\n",
		"data: not-json\n\ndata: {\"choices\":[]}\n\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, stream string) {
		_, _, _, _ = parseSSE(strings.NewReader(stream), func(string) {})
	})
}

func TestParseSSEDispatchWithoutTrailingBlankLine(t *testing.T) {
	// The SSE spec dispatches a final event at EOF even without a blank line.
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"tail\"}}]}"
	msg, _, _, err := parseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "tail" {
		t.Fatalf("final unterminated event lost: %q", msg.Content)
	}
}
