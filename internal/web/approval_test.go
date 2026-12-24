package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

type approvalRun struct {
	id     string
	result <-chan string
}

// startPendingApproval drives the real run_command tool until it blocks on a
// browser approval. The returned channel receives the tool result once the
// approval is answered.
func startPendingApproval(t *testing.T) approvalRun {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	// Other web tests may stop the global runtime. A stopped runtime makes
	// requestWeb deny immediately, so give each approval a live lifecycle.
	agent.StartRuntime()
	t.Cleanup(agent.CancelRuntime)
	agent.SetApprovalWeb()
	t.Cleanup(agent.SetApprovalTerminal)

	idCh := make(chan string, 1)
	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(ev core.Event) {
		if ev.Kind == core.EvApproval {
			select {
			case idCh <- ev.Meta["id"]:
			default:
			}
		}
	}))
	t.Cleanup(unsub)

	tool, ok := agent.LookupTool("run_command")
	if !ok {
		t.Fatal("run_command is not registered")
	}
	sb := &agent.Sandbox{Root: t.TempDir()}
	result := make(chan string, 1)
	go func() {
		result <- tool.Handler(sb, map[string]any{"command": "computah-approval-probe-command"})
	}()

	select {
	case id := <-idCh:
		if id == "" {
			t.Fatal("approval event has no id")
		}
		t.Cleanup(func() { agent.AnswerWebApproval(id, agent.ApproveDeny) })
		return approvalRun{id: id, result: result}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval event")
		return approvalRun{}
	}
}

func (r approvalRun) mustStillBePending(t *testing.T) {
	t.Helper()
	select {
	case result := <-r.result:
		t.Fatalf("approval resolved before a valid HTTP answer; tool returned %q", result)
	case <-time.After(50 * time.Millisecond):
	}
}

func (r approvalRun) resolveAndRead(t *testing.T, decision agent.ApprovalDecision) string {
	t.Helper()
	if !agent.AnswerWebApproval(r.id, decision) {
		t.Fatal("approval id is no longer pending")
	}
	select {
	case result := <-r.result:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("approval was answered but the tool did not finish")
		return ""
	}
}

func TestDashboardApproveRequiresAuthCSRFAndOrigin(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())

	tests := []struct {
		name   string
		mutate func(*http.Request)
		want   int
	}{
		{name: "missing token", mutate: func(r *http.Request) { r.Header.Del("X-Dash-Token") }, want: http.StatusUnauthorized},
		{name: "missing CSRF", mutate: func(r *http.Request) { r.Header.Del("X-CSRF-Token") }, want: http.StatusForbidden},
		{name: "cross origin", mutate: func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, want: http.StatusForbidden},
		{name: "forged origin", mutate: func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:7777.evil.example") }, want: http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pending := startPendingApproval(t)
			req := mutationRequest(t, "/api/approve", "secret-token", `{"id":"`+pending.id+`","decision":"once"}`)
			tc.mutate(req)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.want, w.Body.String())
			}
			pending.mustStillBePending(t)
			// Resolve it out-of-band; the rejected request must not have
			// consumed the id first.
			pending.resolveAndRead(t, agent.ApproveDeny)
		})
	}
}

func TestDashboardApproveEndToEndAndReplay(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	pending := startPendingApproval(t)

	req := mutationRequest(t, "/api/approve", "secret-token", `{"id":"`+pending.id+`","decision":"once"}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("valid approval = %d, want 202; body=%s", w.Code, w.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body["ok"] {
		t.Fatalf("approval response = %q, %v", w.Body.String(), err)
	}
	select {
	case result := <-pending.result:
		if !strings.HasPrefix(result, "exit code:") {
			t.Fatalf("approved command did not run: %q", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval was accepted but the waiting tool was not released")
	}

	// Replaying the same id must not reach a new or already-resolved request.
	replay := mutationRequest(t, "/api/approve", "secret-token", `{"id":"`+pending.id+`","decision":"always"}`)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, replay)
	if rw.Code != http.StatusConflict {
		t.Fatalf("replayed approval = %d, want 409; body=%s", rw.Code, rw.Body.String())
	}
}

func TestDashboardApproveDenyPreventsCommandExecution(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	pending := startPendingApproval(t)

	req := mutationRequest(t, "/api/approve", "secret-token", `{"id":"`+pending.id+`","decision":"deny"}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("valid denial = %d, want 202; body=%s", w.Code, w.Body.String())
	}
	select {
	case result := <-pending.result:
		if !strings.Contains(result, "declined") {
			t.Fatalf("denied tool result = %q", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("denial was accepted but the waiting tool was not released")
	}
}

func TestDashboardApproveStaleIDReturnsConflict(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/approve", "secret-token", `{"id":"apr-stale","decision":"deny"}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("stale approval = %d, want 409; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "no matching pending approval") {
		t.Fatalf("stale approval response = %q", w.Body.String())
	}
}
