package llm

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseRetryAfterSeconds(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"1", time.Second},
		{"120", 2 * time.Minute},
		{"121", MaxRetryAfter},
		{" 2 ", 2 * time.Second},
		{"0", 0},
		{"-1", 0},
		{"", 0},
		{"garbage", 0},
	} {
		if got := ParseRetryAfter(tc.value, now); got != tc.want {
			t.Fatalf("ParseRetryAfter(%q) = %s, want %s", tc.value, got, tc.want)
		}
	}
}

func TestParseRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC).Truncate(time.Second)
	future := now.Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if got := ParseRetryAfter(future, now); got != 30*time.Second {
		t.Fatalf("future HTTP date = %s, want 30s", got)
	}
	past := now.Add(-time.Minute).UTC().Format(http.TimeFormat)
	if got := ParseRetryAfter(past, now); got != 0 {
		t.Fatalf("past HTTP date = %s, want 0", got)
	}
}

func TestChatErrorCapturesRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "42")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
	}))
	t.Cleanup(srv.Close)

	_, err := NewClient(srv.URL, "").Chat(t.Context(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil, StreamCallbacks{})
	var ce *ChatError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v, want ChatError", err)
	}
	if ce.RetryAfter != 42*time.Second || ce.RetryDelay() != 42*time.Second {
		t.Fatalf("RetryAfter = %s, RetryDelay = %s; want 42s", ce.RetryAfter, ce.RetryDelay())
	}
}

func TestChatErrorWithoutRetryAfterKeepsDefaultDelay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	t.Cleanup(srv.Close)

	_, err := NewClient(srv.URL, "").Chat(t.Context(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil, StreamCallbacks{})
	var ce *ChatError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v, want ChatError", err)
	}
	if ce.RetryDelay() != 0 {
		t.Fatalf("RetryDelay() = %s, want 0", ce.RetryDelay())
	}
}
