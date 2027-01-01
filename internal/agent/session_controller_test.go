package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// scriptedModelServer returns one SSE response per request. It lets the
// parity tests exercise the real controller, RunTurn, streaming, persistence,
// and cancellation paths without a live model server.
func scriptedModelServer(t *testing.T, replies []string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode chat request: %v", err)
		}
		mu.Lock()
		i := next
		if next < len(replies)-1 {
			next++
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		content, _ := json.Marshal(replies[i])
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":" + string(content) + "}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestController(t *testing.T, baseURL, root string, initial []Message) (*SessionController, *SessionStore) {
	t.Helper()
	setTestHome(t, t.TempDir())
	st := NewSessionStore(root)
	t.Cleanup(st.Close)
	return NewSessionController(baseURL, "test-model", &Sandbox{Root: root}, st, initial), st
}

func TestSessionStoreCloseRetainsPathAndReopens(t *testing.T) {
	setTestHome(t, t.TempDir())
	st := NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	first := []Message{{Role: "user", Content: "first"}}
	st.Append(first)
	path := st.Path()
	if path == "" || path == st.dir {
		t.Fatalf("append did not open a transcript: %q", path)
	}
	st.Close()
	if !st.Closed() {
		t.Fatal("close did not release the transcript")
	}
	if got := st.Path(); got != path {
		t.Fatalf("path changed after close: got %q, want %q", got, path)
	}
	// Appending after shutdown cleanup must reopen the same file without
	// duplicating messages that are already on disk.
	st.Append(append(first, Message{Role: "assistant", Content: "second"}))
	if got := st.Path(); got != path {
		t.Fatalf("append after close changed transcript: got %q, want %q", got, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("transcript has %d lines, want 2:\n%s", len(lines), data)
	}
}

func TestSessionControllerPromptLifecyclePersists(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	srv := scriptedModelServer(t, []string{"hello from the controller"})
	ctrl, st := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})

	var statuses []string
	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(e core.Event) {
		if e.Kind == core.EvStatus {
			statuses = append(statuses, e.Text)
		}
	}))
	defer unsub()

	result := ctrl.RunPrompt("say hello")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	msgs := ctrl.Snapshot()
	if len(msgs) < 3 || msgs[len(msgs)-1].Content != "hello from the controller" {
		t.Fatalf("turn did not append assistant reply: %+v", msgs)
	}
	ctrl.Shutdown()
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"say hello", "hello from the controller"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("persisted transcript missing %q:\n%s", want, data)
		}
	}
}

func TestSessionControllerShellDoesNotDuplicateStreamedOutput(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	ctrl, _ := newTestController(t, "http://unused", t.TempDir(), nil)

	var terminal bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&terminal, true))
	t.Cleanup(restore)
	unsub := bus.Subscribe(stdoutSub)
	t.Cleanup(unsub)

	result := ctrl.RunShell("printf 'streamed once'")
	if result.Err != nil || result.ExitCode != 0 {
		t.Fatalf("shell result: %+v", result)
	}
	if got := strings.Count(terminal.String(), "streamed once"); got != 1 {
		t.Fatalf("terminal printed shell output %d times, want once: %q", got, terminal.String())
	}
	msgs := ctrl.Snapshot()
	if len(msgs) == 0 {
		t.Fatal("shell command did not add context")
	}
	last := msgs[len(msgs)-1]
	if last.Origin != core.OriginHarness || !strings.Contains(last.Content, "streamed once") {
		t.Fatalf("shell output missing from model context: %+v", last)
	}
}

func TestSessionControllerShellAndFileParity(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("attach me"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl, st := newTestController(t, "http://unused", root, nil)

	shell := ctrl.Submit("!printf shell-output")
	if shell.Err != nil || shell.ExitCode != 0 {
		t.Fatalf("shell result: %+v", shell)
	}
	file := ctrl.Submit("@note.txt")
	if file.Err != nil {
		t.Fatalf("file result: %+v", file)
	}
	ctrl.Shutdown()

	msgs := ctrl.Snapshot()
	var shellSeen, fileSeen bool
	for _, m := range msgs {
		shellSeen = shellSeen || strings.Contains(m.Content, "[shell] $ printf shell-output")
		fileSeen = fileSeen || strings.Contains(m.Content, "[attached note.txt]") && strings.Contains(m.Content, "attach me")
	}
	if !shellSeen || !fileSeen {
		t.Fatalf("shell/file parity missing: shell=%v file=%v messages=%+v", shellSeen, fileSeen, msgs)
	}
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "shell-output") || !strings.Contains(string(data), "attach me") {
		t.Fatalf("shell/file operations not persisted: %s", data)
	}
}

func TestSessionControllerCancelsAndPersistsTurn(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
	}))
	defer func() {
		close(release)
		srv.Close()
	}()
	ctrl, st := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})
	done := make(chan TurnResult, 1)
	go func() { done <- ctrl.RunPrompt("cancel me") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("model request did not start")
	}
	CancelRuntime()
	select {
	case res := <-done:
		if res.Err == nil {
			t.Fatal("cancelled turn should report cancellation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("controller did not unwind cancellation")
	}
	ctrl.Shutdown()
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "cancel me") {
		t.Fatalf("cancelled prompt not persisted: %s", data)
	}
}

func TestSessionControllerModelCommandUsesController(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	ctrl, _ := newTestController(t, "http://unused", t.TempDir(), nil)
	res := ctrl.RunCommand("/model chosen-model")
	if !res.Handled || ctrl.Model() != "chosen-model" {
		t.Fatalf("model command did not update controller: handled=%v model=%q", res.Handled, ctrl.Model())
	}
	res = ctrl.RunCommand("/model")
	if !strings.Contains(res.Output, "chosen-model") {
		t.Fatalf("model query did not use controller: %q", res.Output)
	}
}

func TestSessionControllerRejectsWorkAfterShutdown(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	ctrl, _ := newTestController(t, "http://unused", t.TempDir(), nil)
	ctrl.Shutdown()
	res := ctrl.RunPrompt("too late")
	if res.Err == nil || res.Err != context.Canceled {
		t.Fatalf("post-shutdown prompt error = %v, want context.Canceled", res.Err)
	}
}

func TestSessionControllerOneShotExitCodeStaysZero(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	ctrl, _ := newTestController(t, "http://unused", t.TempDir(), nil)
	ctrl.Shutdown()
	if got := ctrl.ExitCode(); got != 0 {
		t.Fatalf("normal one-shot shutdown exit code = %d, want 0", got)
	}
}

func TestSessionControllerModelFailureSetsExitCode(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad model", http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	oldRetries := chatRetryAttempts
	chatRetryAttempts = 1
	t.Cleanup(func() { chatRetryAttempts = oldRetries })
	ctrl, _ := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})

	result := ctrl.RunPrompt("fail")
	if result.Err == nil {
		t.Fatal("terminal model failure must return an error")
	}
	if got := ctrl.ExitCode(); got != 1 {
		t.Fatalf("failed model turn exit code = %d, want 1", got)
	}
}

func TestSessionControllerPostTurnHookRuns(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	oldHooks, oldRoot := hooks, curRoot
	t.Cleanup(func() { hooks, curRoot = oldHooks, oldRoot })
	root := t.TempDir()
	hooks = map[string]string{"post_turn": "printf hook-ran >> hook.out"}
	curRoot = root
	srv := scriptedModelServer(t, []string{"done"})
	ctrl, _ := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "test"}})

	result := ctrl.RunPrompt("finish")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	data, err := os.ReadFile(filepath.Join(root, "hook.out"))
	if err != nil {
		t.Fatalf("post_turn hook did not run: %v", err)
	}
	if string(data) != "hook-ran" {
		t.Fatalf("post_turn output = %q, want hook-ran", data)
	}
}

func TestSessionControllerPlanRunsThroughFrontendApproval(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	setTestHome(t, t.TempDir())
	approvals.mu.Lock()
	oldMode, oldHandler := approvals.mode, approvals.tuiHandler
	approvals.mu.Unlock()
	t.Cleanup(func() {
		approvals.mu.Lock()
		approvals.mode, approvals.tuiHandler = oldMode, oldHandler
		approvals.mu.Unlock()
	})
	approvalSeen := make(chan struct{}, 1)
	SetApprovalTUI(func(id, prompt, tool string, allowAlways bool) ApprovalDecision {
		approvalSeen <- struct{}{}
		return ApproveDeny
	})
	srv := scriptedModelServer(t, []string{"plan text"})
	ctrl, _ := newTestController(t, srv.URL, t.TempDir(), []Message{{Role: "system", Content: "test"}})

	result := ctrl.RunPlan("make a plan")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	select {
	case <-approvalSeen:
	default:
		t.Fatal("plan approval did not use the active frontend")
	}
	if len(currentTools(turnPolicy{})) != len(DefaultRuntime().ToolRegistry().snapshot()) {
		t.Fatal("tool policy leaked after the turn")
	}
}

func TestSessionControllerDistilledTurnDoesNotPersistWireTranscript(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	oldContextV2 := runtimeContextV2()
	t.Cleanup(func() { setRuntimeContextV2(oldContextV2) })
	setRuntimeContextV2(true)
	srv := scriptedModelServer(t, []string{"done"})
	ctrl, st := newTestController(t, srv.URL, t.TempDir(), []Message{{Role: "system", Content: "test"}})

	result := ctrl.RunPrompt("keep canonical")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	ctrl.Shutdown()
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "keep canonical") {
		t.Fatalf("canonical prompt missing from session: %s", data)
	}
	var sawDistilled bool
	for _, line := range strings.Split(string(data), "\n") {
		var msg Message
		if json.Unmarshal([]byte(line), &msg) == nil {
			sawDistilled = sawDistilled || strings.Contains(msg.Content, "distilled")
		}
	}
	if sawDistilled {
		t.Fatalf("wire-only distilled content leaked into canonical session: %s", data)
	}
}
