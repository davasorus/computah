package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMaxModelTurnsStopsBeforeAdditionalRequest(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte(sseToolCallFrame(t, 0, "call_1", "read_file", `{"path":"go.mod"}`) +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	ctrl, _ := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "sys"}})
	result := ctrl.RunPromptWithPolicy("read the file", turnPolicy{maxModelTurns: 1})
	if !errors.Is(result.Err, errMaxModelTurns) {
		t.Fatalf("error = %v, want %v", result.Err, errMaxModelTurns)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("model requests = %d, want 1", got)
	}
	if ctrl.CanRetry() {
		t.Fatal("a deterministic turn-budget stop must not be retryable")
	}
}

func TestMaxModelTurnsAllowsCompletionWithinBudget(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	srv := scriptedModelServer(t, []string{"done"})
	ctrl, _ := newTestController(t, srv.URL, t.TempDir(), []Message{{Role: "system", Content: "sys"}})
	result := ctrl.RunPromptWithPolicy("finish", turnPolicy{maxModelTurns: 2})
	if result.Err != nil {
		t.Fatalf("turn within budget failed: %v", result.Err)
	}
	last := result.Messages[len(result.Messages)-1]
	if last.Role != "assistant" || last.Content != "done" {
		t.Fatalf("last message = %+v", last)
	}
}

func TestExecJSONOmitsDiagnosticsFromStdout(t *testing.T) {
	stdout, stderr, code := runExecHelper(t, "json", true)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr)
	}
	var out ExecOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("stdout is not pure JSON: %q: %v", stdout, err)
	}
	if strings.Contains(stdout, "session saved") || strings.Contains(stdout, "tip:") {
		t.Fatalf("diagnostics leaked into JSON stdout: %q", stdout)
	}
}
