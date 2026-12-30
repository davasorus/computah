package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

// requestCaptureServer records the exact chat requests while returning a
// scripted assistant reply for each call.
type requestCaptureServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []ChatRequest
	replies  []string
}

func newRequestCaptureServer(t *testing.T, replies []string) *requestCaptureServer {
	t.Helper()
	c := &requestCaptureServer{replies: replies}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode chat request: %v", err)
		}
		c.mu.Lock()
		c.requests = append(c.requests, req)
		idx := len(c.requests) - 1
		c.mu.Unlock()
		if idx >= len(c.replies) {
			idx = len(c.replies) - 1
		}
		content, _ := json.Marshal(c.replies[idx])
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":" + string(content) + "}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *requestCaptureServer) request(t *testing.T, idx int) ChatRequest {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx < 0 || idx >= len(c.requests) {
		t.Fatalf("request %d not made; got %d", idx, len(c.requests))
	}
	return c.requests[idx]
}

func requestText(req ChatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role)
		b.WriteString(": ")
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

func staleToolConversation() []Message {
	call := Message{Role: "assistant", Content: "I will read it."}
	call.ToolCalls = []ToolCall{{ID: "call-1", Type: "function"}}
	call.ToolCalls[0].Function.Name = "read_file"
	call.ToolCalls[0].Function.Arguments = `{"path":"db.go"}`
	return []Message{
		{Role: "system", Content: "system prompt", Origin: OriginSystem},
		userMessage("refactor the database"),
		call,
		{Role: "tool", ToolCallID: "call-1", Content: "STALE_TOOL_OUTPUT " + strings.Repeat("x", 5000)},
		{Role: "assistant", Content: "The refactor is complete."},
		userMessage("now fix the repository mapping"),
	}
}

func preserveContextV2(t *testing.T) {
	t.Helper()
	old := runtimeContextV2()
	setRuntimeContextV2(true)
	t.Cleanup(func() { setRuntimeContextV2(old) })
}

func TestRunTurnResultDistillsWireRequestButReturnsCanonical(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	preserveContextV2(t)

	srv := newRequestCaptureServer(t, []string{"new answer"})
	sb := &Sandbox{Root: t.TempDir()}
	sb.RecordMutation("db.go")
	canonical := staleToolConversation()

	out, err := runTurnResult(srv.URL, "test-model", sb, &SessionStore{}, canonical)
	if err != nil {
		t.Fatal(err)
	}
	req := srv.request(t, 0)
	text := requestText(req)
	if strings.Contains(text, "STALE_TOOL_OUTPUT") {
		t.Fatalf("distilled request contains stale tool output: %s", text)
	}
	for _, m := range req.Messages {
		if m.Role == "tool" || len(m.ToolCalls) > 0 {
			t.Fatalf("distilled request contains tool-call traffic: %+v", req.Messages)
		}
	}
	if !strings.Contains(text, "now fix the repository mapping") {
		t.Fatalf("newest user instruction missing: %s", text)
	}
	if !strings.Contains(text, "Files modified this session: db.go") {
		t.Fatalf("session state missing from request: %s", text)
	}
	if len(out) != len(canonical)+1 || out[len(out)-1].Content != "new answer" {
		t.Fatalf("canonical transcript was not preserved with new reply: %+v", out)
	}
}

func TestControllerDistillUsesSessionTodos(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	oldTodos := currentTodos()
	setTodos([]todoItem{{Text: "global checklist"}})
	t.Cleanup(func() { setTodos(oldTodos) })

	srv := newRequestCaptureServer(t, []string{"done"})
	rt := NewRuntime()
	rt.SetContextV2(true)
	rt.SetVerifyCommand("")
	root := t.TempDir()
	st := NewSessionStore(root)
	t.Cleanup(st.Close)
	session := rt.NewSession()
	ctrl := NewSessionControllerWithSession(rt, session, srv.URL, "test-model",
		&Sandbox{Root: root}, st, []Message{{Role: "system", Content: "sys", Origin: OriginSystem}})
	t.Cleanup(ctrl.Shutdown)
	session.setTodos([]todoItem{{Text: "session checklist"}})

	res := ctrl.RunPrompt("do work")
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	text := requestText(srv.request(t, 0))
	if !strings.Contains(text, "session checklist") {
		t.Fatalf("session checklist missing from distilled request: %s", text)
	}
	if strings.Contains(text, "global checklist") {
		t.Fatalf("global checklist leaked into session request: %s", text)
	}
}

func TestVerifyLoopRequestRetainsLiveFeedbackAndDropsToolTraffic(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	preserveContextV2(t)
	oldVerify, oldAttempts := verifyCommand, maxFixAttempts
	t.Cleanup(func() { verifyCommand, maxFixAttempts = oldVerify, oldAttempts })
	verifyCommand, maxFixAttempts = "exit 1", 1

	srv := newRequestCaptureServer(t, []string{"fix attempted"})
	root := t.TempDir()
	sb := &Sandbox{Root: root}
	sb.RecordMutation("db.go") // modified count 1 > modifiedBefore 0
	canonical := append(staleToolConversation(),
		Message{Role: "assistant", Content: "I changed the mapping."},
	)

	out, err := runVerifyLoopResult(srv.URL, "test-model", sb, &SessionStore{}, canonical, 0)
	if err != nil {
		t.Fatal(err)
	}
	req := srv.request(t, 0)
	text := requestText(req)
	if !strings.Contains(text, "[verify]") || !strings.Contains(text, "Fix the underlying problem") {
		t.Fatalf("verify feedback missing from fix request: %s", text)
	}
	last := req.Messages[len(req.Messages)-1].Content
	if !strings.Contains(last, "[verify]") {
		t.Fatalf("verify feedback must be the final instruction: %q", last)
	}
	if strings.Contains(text, "STALE_TOOL_OUTPUT") {
		t.Fatalf("verify request contains stale tool output: %s", text)
	}
	if out[len(out)-1].Content != "fix attempted" {
		t.Fatalf("canonical verify result missing assistant reply: %+v", out[len(out)-1])
	}
}

func TestPlanRequestsAreDistilledAndApprovalIsLiveInstruction(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	preserveContextV2(t)
	oldVerify := runtimeVerifyCommand()
	setRuntimeVerifyCommand("")
	t.Cleanup(func() { setRuntimeVerifyCommand(oldVerify) })

	approvals.mu.Lock()
	oldMode, oldHandler := approvals.mode, approvals.tuiHandler
	approvals.mu.Unlock()
	t.Cleanup(func() {
		approvals.mu.Lock()
		approvals.mode, approvals.tuiHandler = oldMode, oldHandler
		approvals.mu.Unlock()
	})
	SetApprovalTUI(func(id, prompt, tool string, allowAlways bool) ApprovalDecision { return ApproveOnce })

	srv := newRequestCaptureServer(t, []string{"the plan", "executed"})
	ctrl, _ := newTestController(t, srv.URL, t.TempDir(), []Message{{Role: "system", Content: "sys", Origin: OriginSystem}})
	result := ctrl.RunPlan("inspect the repository")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if len(srv.requests) != 2 {
		t.Fatalf("plan + execution requests = %d, want 2", len(srv.requests))
	}
	planReq := srv.request(t, 0)
	if !strings.Contains(requestText(planReq), "PLAN MODE (read-only): inspect the repository") {
		t.Fatalf("plan task missing from distilled request: %s", requestText(planReq))
	}
	execReq := srv.request(t, 1)
	last := execReq.Messages[len(execReq.Messages)-1]
	if last.Role != "user" || last.Content != promptPlanApproved() {
		t.Fatalf("approval must be the final wire instruction: %+v", last)
	}
	for _, req := range []ChatRequest{planReq, execReq} {
		for _, m := range req.Messages {
			if m.Role == "tool" || len(m.ToolCalls) > 0 {
				t.Fatalf("plan request contains tool-call traffic: %+v", req.Messages)
			}
		}
	}
}

func TestContextV2ConfigDefaultsOnAndHonorsFalse(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 != nil {
		t.Fatal("omitted context_v2 must remain nil")
	}
	if !(cfg.ContextV2 == nil || *cfg.ContextV2) {
		t.Fatal("omitted context_v2 must enable distillation")
	}
	if err := json.Unmarshal([]byte(`{"context_v2":false}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 == nil || *cfg.ContextV2 {
		t.Fatal("explicit context_v2=false must be distinguishable")
	}
	if cfg.ContextV2 == nil || *cfg.ContextV2 != false {
		t.Fatal("explicit false must disable distillation")
	}
}

func TestFormatTokenEstimateAvoidsZeroK(t *testing.T) {
	if got := formatTokenEstimate(0); got != "0" {
		t.Fatalf("0 tokens = %q", got)
	}
	if got := formatTokenEstimate(999); got != "999" {
		t.Fatalf("999 tokens = %q", got)
	}
	if got := formatTokenEstimate(1500); got != "1.5k" {
		t.Fatalf("1500 tokens = %q", got)
	}
}

// Ensure the core origin constants remain the values the distiller uses.
func TestContextRequestOriginsRemainDistinct(t *testing.T) {
	if core.OriginUser == core.OriginHarness || core.OriginHarness == core.OriginSystem {
		t.Fatalf("origin constants collapsed: %q %q %q", core.OriginUser, core.OriginHarness, core.OriginSystem)
	}
}
