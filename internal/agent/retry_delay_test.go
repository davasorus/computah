package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryDelayUsesServerValue(t *testing.T) {
	plain := errors.New("transient")
	if got := retryDelay(plain); got != time.Second {
		t.Fatalf("plain error delay = %s, want 1s", got)
	}
	ce := &ChatError{Retryable: true, RetryAfter: 7 * time.Second, Err: errors.New("busy")}
	if got := retryDelay(ce); got != 7*time.Second {
		t.Fatalf("ChatError delay = %s, want 7s", got)
	}
	ce.RetryAfter = 0
	if got := retryDelay(ce); got != time.Second {
		t.Fatalf("zero RetryAfter delay = %s, want 1s", got)
	}
}

// The retry must wait the server's Retry-After interval, not the fixed 1s
// fallback. A 30s header would make this test slow, so use 1s and measure.
func TestStreamChatHonorsRetryAfter(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
	}))
	t.Cleanup(srv.Close)

	old := chatRetryAttempts
	chatRetryAttempts = 2
	t.Cleanup(func() { chatRetryAttempts = old })

	start := time.Now()
	_, _, _, _ = streamChatContextWithPolicy(t.Context(), srv.URL, "test-model",
		[]Message{{Role: "user", Content: "hi"}}, turnPolicy{})
	elapsed := time.Since(start)

	if got := hits.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
	if elapsed < 900*time.Millisecond {
		t.Fatalf("retry waited %s; Retry-After 1s was not honored", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("retry waited %s; expected about 1s", elapsed)
	}
}

// A long Retry-After must not delay cancellation of the turn.
func TestStreamChatRetryWaitStopsOnCancel(t *testing.T) {
	first := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case first <- struct{}{}:
		default:
		}
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
	}))
	t.Cleanup(srv.Close)

	old := chatRetryAttempts
	chatRetryAttempts = 2
	t.Cleanup(func() { chatRetryAttempts = old })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _, _ = streamChatContextWithPolicy(ctx, srv.URL, "test-model",
			[]Message{{Role: "user", Content: "hi"}}, turnPolicy{})
	}()
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the request")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("retry wait did not stop on cancellation")
	}
}
