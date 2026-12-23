package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// TestHeadlessBrowserSubmissionIsLiteralAndWhitespaceExact proves the
// dashboard path does not trim the payload or execute its prefix. The model
// server captures the user message that reaches the wire.
func TestHeadlessBrowserSubmissionIsLiteralAndWhitespaceExact(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	t.Cleanup(core.ResetBrowserIntakeForTest)

	agent.StartRuntime()
	t.Cleanup(agent.CancelRuntime)
	t.Cleanup(func() { agent.StartRuntime() })

	const input = "  /compact\nkeep this whitespace  "
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if len(body.Messages) > 0 {
			select {
			case requests <- body.Messages[len(body.Messages)-1].Content:
			default:
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	if !core.EnqueueBrowserSubmission(input) {
		t.Fatal("could not enqueue browser prompt")
	}
	done := make(chan struct{})
	go func() {
		RunHeadless(server.URL, "m", &agent.Sandbox{Root: t.TempDir()}, st, nil)
		close(done)
	}()

	select {
	case got := <-requests:
		if got != input {
			t.Fatalf("wire user message = %q, want exact payload %q", got, input)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("browser prompt did not reach the model")
	}
	agent.CancelRuntime()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("headless did not stop")
	}
}
