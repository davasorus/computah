package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func testSSEFrame(t *testing.T, index int, id, name, args string) string {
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

func TestParseSSEToolCallBounds(t *testing.T) {
	for _, index := range []int{-1, -100, MaxSSEToolCalls, MaxSSEToolCalls + 1, 1 << 30} {
		if _, _, _, err := ParseSSE(strings.NewReader(testSSEFrame(t, index, "", "read_file", `{}`)), nil); !errors.Is(err, ErrStreamMalformed) {
			t.Fatalf("index %d must return ErrStreamMalformed, got %v", index, err)
		}
	}

	stream := testSSEFrame(t, 0, "c0", "read_file", `{}`)
	stream += testSSEFrame(t, MaxSSEToolCalls-1, "clast", "list_dir", `{}`)
	stream += "data: [DONE]\n\n"
	msg, _, _, err := ParseSSE(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != MaxSSEToolCalls {
		t.Fatalf("tool call slots = %d, want %d", len(msg.ToolCalls), MaxSSEToolCalls)
	}
}

func TestParseSSEArgumentBounds(t *testing.T) {
	big := strings.Repeat("a", MaxSSEToolCallArgs+1)
	if _, _, _, err := ParseSSE(strings.NewReader(testSSEFrame(t, 0, "", "write_file", big)), nil); !errors.Is(err, ErrStreamMalformed) {
		t.Fatalf("per-call arguments must fail, got %v", err)
	}

	chunk := strings.Repeat("b", MaxSSEToolCallArgs)
	stream := ""
	for i := 0; i < (MaxSSEToolCallArgsAll/MaxSSEToolCallArgs)+1; i++ {
		stream += testSSEFrame(t, i, "", "write_file", chunk)
	}
	if _, _, _, err := ParseSSE(strings.NewReader(stream), nil); !errors.Is(err, ErrStreamMalformed) {
		t.Fatalf("total arguments must fail, got %v", err)
	}

	name := strings.Repeat("n", 1025)
	if _, _, _, err := ParseSSE(strings.NewReader(testSSEFrame(t, 0, "", name, "")), nil); !errors.Is(err, ErrStreamMalformed) {
		t.Fatalf("long name must fail, got %v", err)
	}
}

func TestMergeSSENameStyles(t *testing.T) {
	cases := []struct {
		name  string
		frags []string
		want  string
	}{
		{"single", []string{"read_file"}, "read_file"},
		{"fragments", []string{"read", "_", "file"}, "read_file"},
		{"cumulative", []string{"read", "read_file", "read_file"}, "read_file"},
		{"repeated", []string{"read_file", "read_file"}, "read_file"},
		{"empty first", []string{"", "ls", ""}, "ls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			for _, frag := range tc.frags {
				got = MergeSSEName(got, frag)
			}
			if got != tc.want {
				t.Fatalf("MergeSSEName(%q) = %q, want %q", tc.frags, got, tc.want)
			}
		})
	}
}

func TestParseSSEFormatsAndCallbacks(t *testing.T) {
	stream := ": comment\r\n" +
		"data: {\"choices\":[{\"delta\":\r\n" +
		"data: {\"content\":\"hello\"}}]}\r\n\r\n" +
		"data: [DONE]\r\n\r\n"
	var tokens, reasoning strings.Builder
	firstByte := 0
	msg, _, think, err := ParseSSEWithCallbacks(strings.NewReader(stream), func(tok string) {
		tokens.WriteString(tok)
	}, StreamCallbacks{
		OnReasoning: func(chars int) { reasoning.WriteString(strings.Repeat("x", chars)) },
		OnFirstByte: func() { firstByte++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "hello" || tokens.String() != "hello" {
		t.Fatalf("content = %q / %q", msg.Content, tokens.String())
	}
	if firstByte != 1 {
		t.Fatalf("first-byte callbacks = %d, want 1", firstByte)
	}

	reason := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n" +
		"data: [DONE]\n\n"
	_, _, think, err = ParseSSEWithCallbacks(strings.NewReader(reason), nil, StreamCallbacks{
		OnReasoning: func(chars int) { reasoning.WriteString(strings.Repeat("y", chars)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if think.Chars != len("think") {
		t.Fatalf("reasoning chars = %d", think.Chars)
	}
}

func TestParseSSETruncationAndReadErrors(t *testing.T) {
	head := "data: not-json\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n"
	readErr := errors.New("connection lost")
	var got string
	_, _, _, err := ParseSSE(io.MultiReader(strings.NewReader(head), iotest.ErrReader(readErr)), func(tok string) { got += tok })
	if !errors.Is(err, readErr) {
		t.Fatalf("err = %v, want read error", err)
	}
	if got != "one" {
		t.Fatalf("streamed = %q", got)
	}

	msg, _, _, err := ParseSSE(strings.NewReader(`data: {"choices":[{"delta":{"content":"tail"}}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "tail" {
		t.Fatalf("final event lost: %q", msg.Content)
	}
}

func TestRequestOmitsLocalOrigin(t *testing.T) {
	req := Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi", Origin: "user"}}, Stream: true}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "origin") {
		t.Fatalf("origin leaked into wire request: %s", data)
	}
	if strings.Contains(string(data), `"content":null`) {
		t.Fatalf("content must remain a string: %s", data)
	}
}

func TestSetAuth(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://localhost/v1/models", nil)
	SetAuth(req, "")
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("local request gained auth %q", got)
	}
	SetAuth(req, "secret")
	if got := req.Header.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("authorization = %q", got)
	}
}

func TestModelDiscoveryAndEmbeddingsUseAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"embed-model"},{"id":"chat-model"}]}`)
		case "/v1/embeddings":
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,2]},{"index":1,"embedding":[3,4]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "secret")
	model, err := client.FirstModel()
	if err != nil || model != "chat-model" {
		t.Fatalf("FirstModel = %q, %v", model, err)
	}
	models, err := client.ListModels()
	if err != nil || len(models) != 1 || models[0] != "chat-model" {
		t.Fatalf("ListModels = %v, %v", models, err)
	}
	vectors, err := client.Embed(t.Context(), "embed-model", []string{"a", "b"})
	if err != nil || len(vectors) != 2 || len(vectors[0]) != 2 || vectors[1][1] != 4 {
		t.Fatalf("Embed = %v, %v", vectors, err)
	}
}

func TestChatErrorsAndCancellation(t *testing.T) {
	cases := []struct {
		name      string
		handler   http.HandlerFunc
		wantKind  ChatErrorKind
		wantRetry bool
	}{
		{"bad request", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"bad request"}}`, http.StatusBadRequest)
		}, ErrKindClient, false},
		{"rate limited", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
		}, ErrKindRateLimit, true},
		{"server", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
		}, ErrKindServer, true},
		{"model stream", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"context length exceeded\"}}\n\n")
		}, ErrKindModel, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			_, err := NewClient(srv.URL, "").Chat(t.Context(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil, StreamCallbacks{})
			var ce *ChatError
			if !errors.As(err, &ce) {
				t.Fatalf("error is not ChatError: %v (%T)", err, err)
			}
			if ce.Kind != tc.wantKind || ce.Retryable != tc.wantRetry {
				t.Fatalf("kind/retry = %v/%v, want %v/%v", ce.Kind, ce.Retryable, tc.wantKind, tc.wantRetry)
			}
		})
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	_, err = NewClient("http://"+addr, "").Chat(t.Context(), Request{Model: "m"}, nil, StreamCallbacks{})
	var ce *ChatError
	if !errors.As(err, &ce) || ce.Kind != ErrKindConnection || !ce.Retryable {
		t.Fatalf("connection error = %v", err)
	}

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	t.Cleanup(slow.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	_, err = NewClient(slow.URL, "").Chat(ctx, Request{Model: "m"}, nil, StreamCallbacks{})
	if !errors.As(err, &ce) || ce.Kind != ErrKindTimeout || !ce.Retryable {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestDefaultHTTPClientHasNoWallClockTimeout(t *testing.T) {
	if DefaultHTTPClient.Timeout != 0 {
		t.Fatalf("Timeout = %s", DefaultHTTPClient.Timeout)
	}
	tr, ok := DefaultHTTPClient.Transport.(*http.Transport)
	if !ok || tr.DialContext == nil {
		t.Fatal("default transport must bound connection establishment")
	}
}
