package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestChatAllowsSlowStreamingResponse guards against reintroducing an
// overall http.Client timeout. Host suspend/resume and slow local prompt
// evaluation must not be bounded by wall-clock time. The request context is
// still the explicit cancellation path.
func TestChatAllowsSlowStreamingResponse(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })

	if httpClient.Timeout != 0 {
		t.Fatalf("shared model client must have no wall-clock timeout, got %s", httpClient.Timeout)
	}
	tr, ok := httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("model client transport = %T, want *http.Transport", httpClient.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("model client must bound connection establishment")
	}

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"after the wait\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	done := make(chan struct {
		msg Message
		err error
	}, 1)
	go func() {
		msg, _, err := chat(t.Context(), srv.URL, "test-model", []Message{{Role: "user", Content: "wait"}}, nil)
		done <- struct {
			msg Message
			err error
		}{msg, err}
	}()
	// Simulate a delay longer than any old short client timeout. Do not wait
	// 15 minutes in a unit test; the transport assertion above catches the
	// original bug, and this proves a delayed first byte still streams.
	time.Sleep(250 * time.Millisecond)
	close(release)
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("slow response failed: %v", got.err)
		}
		if got.msg.Content != "after the wait" {
			t.Fatalf("slow response content = %q", got.msg.Content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow streaming response did not complete")
	}
}
