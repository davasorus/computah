package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// failingThenSucceedingServer fails the first model request with a terminal
// HTTP 400 (not retryable inside streamChat), then returns a valid SSE reply.
// This exercises the frontend-visible failure and explicit retry path.
func failingThenSucceedingServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			http.Error(w, `{"error":{"message":"model unavailable"}}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func countUserMessages(messages []Message, text string) int {
	n := 0
	for _, m := range messages {
		if m.Role == "user" && m.Content == text {
			n++
		}
	}
	return n
}

func TestSessionControllerRetryReusesFailedTurnWithoutDuplicatingPrompt(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	srv, requests := failingThenSucceedingServer(t)
	ctrl, _ := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})

	failed := ctrl.RunPrompt("recover this turn")
	if failed.Err == nil {
		t.Fatal("first model request should fail")
	}
	if !ctrl.CanRetry() {
		t.Fatal("failed turn must be retryable")
	}
	if got := countUserMessages(ctrl.Snapshot(), "recover this turn"); got != 1 {
		t.Fatalf("failed prompt recorded %d times, want 1", got)
	}

	retried := ctrl.RetryLastTurn()
	if retried.Err != nil {
		t.Fatalf("retry failed: %v", retried.Err)
	}
	if ctrl.CanRetry() {
		t.Fatal("successful retry must clear retry state")
	}
	if got := countUserMessages(ctrl.Snapshot(), "recover this turn"); got != 1 {
		t.Fatalf("retry duplicated the user prompt: count=%d messages=%+v", got, ctrl.Snapshot())
	}
	if requests.Load() < 2 {
		t.Fatalf("retry did not reach the model: requests=%d", requests.Load())
	}
	last := ctrl.Snapshot()
	if got := last[len(last)-1].Content; got != "recovered" {
		t.Fatalf("retry response = %q, want recovered", got)
	}
	// Recovery must exit the failed state's exit code only on a later failure;
	// a successful retry leaves the recorded failure for the process result.
	if ctrl.ExitCode() != 1 {
		t.Fatalf("failed process exit code = %d, want 1", ctrl.ExitCode())
	}
}

func TestSessionControllerRetypedSamePromptStartsNewTurn(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	srv, _ := failingThenSucceedingServer(t)
	ctrl, _ := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})

	if res := ctrl.RunPrompt("same words"); res.Err == nil {
		t.Fatal("first model request should fail")
	}
	res := ctrl.RunPrompt("same words")
	if res.Err != nil {
		t.Fatalf("deliberately re-typed prompt should run normally: %v", res.Err)
	}
	if got := countUserMessages(ctrl.Snapshot(), "same words"); got != 2 {
		t.Fatalf("re-typed prompt must append as a new user turn, count=%d", got)
	}
	if ctrl.CanRetry() {
		t.Fatal("successful turn must clear retry state")
	}
	if last := ctrl.Snapshot(); last[len(last)-1].Content != "recovered" {
		t.Fatalf("new turn did not receive model reply: %+v", last)
	}
}

func TestSessionControllerRetryWithoutFailureReturnsSentinel(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	ctrl, _ := newTestController(t, "http://unused", t.TempDir(), nil)
	res := ctrl.RetryLastTurn()
	if res.Err != ErrNoTurnToRetry {
		t.Fatalf("RetryLastTurn error = %v, want ErrNoTurnToRetry", res.Err)
	}
	if !strings.Contains(ErrNoTurnToRetry.Error(), "no failed turn") {
		t.Fatalf("unexpected sentinel: %v", ErrNoTurnToRetry)
	}
}
