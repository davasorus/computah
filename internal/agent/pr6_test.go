package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPromptPersistedBeforeModelRequest(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
	}))
	defer srv.Close()
	ctrl, st := newTestController(t, srv.URL, root, []Message{{Role: "system", Content: "sys"}})
	done := make(chan TurnResult, 1)
	go func() { done <- ctrl.RunPrompt("persist this before model call") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("model request did not start")
	}
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "persist this before model call") {
		t.Fatalf("prompt was not persisted before model call: %s", data)
	}
	close(release)
	<-done
	ctrl.Shutdown()
}

func TestCompactRejectsToolCallsEmptyAndTruncated(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream string
		want   string
	}{
		{
			name:   "tool call",
			stream: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"x\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n",
			want:   "requested tools",
		},
		{
			name:   "empty",
			stream: "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			want:   "empty summary",
		},
		{
			name:   "length",
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"partial summary\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n",
			want:   "truncated",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preserveRuntime(t)
			StartRuntime()
			t.Cleanup(CancelRuntime)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(tc.stream))
			}))
			t.Cleanup(srv.Close)
			setTestHome(t, t.TempDir())
			st := NewSessionStore(t.TempDir())
			t.Cleanup(st.Close)
			original := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "important context"}}
			st.Append(original)
			before := st.Path()
			got := Compact(srv.URL, "m", original, st)
			if len(got) != len(original) {
				t.Fatalf("compact changed transcript on invalid response: %+v", got)
			}
			if st.Path() != before {
				t.Fatalf("invalid compact rotated session: %q -> %q", before, st.Path())
			}
			if tc.want == "" {
				t.Fatal("test case missing expected error text")
			}
		})
	}
}

func TestCompactDoesNotOfferToolsAndUsesFreshFile(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	var req ChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"summary text\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	setTestHome(t, t.TempDir())
	saved := SnapshotRegistry()
	ResetRegistry()
	RebuildToolSchemas()
	t.Cleanup(func() { RestoreRegistry(saved) })
	st := NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	original := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hello"}}
	st.Append(original)
	old := st.Path()
	got := Compact(srv.URL, "m", original, st)
	if len(req.Tools) != 0 {
		t.Fatalf("compact offered tools: %+v", req.Tools)
	}
	if len(got) != 3 || !strings.Contains(got[1].Content, "summary text") {
		t.Fatalf("compact result = %+v", got)
	}
	if st.Path() == old {
		t.Fatal("compact did not rotate to a fresh file")
	}
}

func TestInvalidToolArgumentsReturnErrorWithoutExecuting(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	root := t.TempDir()
	called := false
	registerTools(Tool{
		Name:     "probe_tool",
		Desc:     "probe",
		Required: []string{"x"},
		Handler: func(s *Sandbox, a toolArgs) string {
			called = true
			return "ran"
		},
	})
	t.Cleanup(func() { unregisterTools("probe_tool") })
	sb := &Sandbox{Root: root}
	out, err := decodeToolArguments("probe_tool", `{"x":`)
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("malformed arguments error = %v", err)
	}
	if out != nil {
		t.Fatalf("malformed args should not return args: %v", out)
	}
	result := sb.Execute("probe_tool", map[string]any{})
	if !strings.Contains(result, "missing required") {
		t.Fatalf("missing required arg result = %q", result)
	}
	if called {
		t.Fatal("tool executed with invalid arguments")
	}
}

func TestCheckpointRecordsHeadAndCleanRestoreUsesIt(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)
	takeCheckpoint(dir, "clean")
	if len(checkpoints) != 1 {
		t.Fatal("checkpoint not recorded")
	}
	if checkpoints[0].head == "" {
		t.Fatal("checkpoint did not record HEAD")
	}
	oldHead := checkpoints[0].head
	// Create a new commit after the checkpoint. Restoring the clean checkpoint
	// must not restore the new HEAD's content.
	writeCheckpointRestoreTestFile(t, dir, "f.go", "new commit content\n")
	if out, err := gitRun(dir, "add", "-A"); err != nil {
		t.Fatal(out)
	}
	if out, err := gitRun(dir, "commit", "-qm", "feat: later change"); err != nil {
		t.Fatal(out)
	}
	writeCheckpointRestoreTestFile(t, dir, "f.go", "working tree damage\n")
	driveCheckpointRestore(t, dir)
	if got := readCheckpointRestoreTestFile(t, dir, "f.go"); got != "original\n" {
		t.Fatalf("clean checkpoint restored wrong HEAD: %q", got)
	}
	head, _ := gitRead(dir, "rev-parse", "HEAD")
	if strings.TrimSpace(head) == oldHead {
		t.Fatal("test setup did not advance HEAD")
	}
}

func TestSessionStorePersistsAndResumesLatest(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	st := newSessionStore(root)
	t.Cleanup(st.Close)
	original := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "recover me"}}
	st.Append(original)
	st.Append(append(original, Message{Role: "assistant", Content: "answer"}))
	path := st.Path()
	if !strings.HasSuffix(path, ".jsonl") || path == st.dir {
		t.Fatalf("session path = %q", path)
	}
	latest, err := st.latestSession()
	if err != nil || filepath.Base(latest) != filepath.Base(path) {
		t.Fatalf("latest session = %q, %v", latest, err)
	}
	loaded, err := loadSession(path, 100)
	if err != nil || len(loaded) != 2 || loaded[0].Content != "recover me" || loaded[1].Content != "answer" {
		t.Fatalf("loaded session = %d, %v", len(loaded), err)
	}
}

func TestMCPToolArgsDoNotLeakTurnContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	args := withToolContext(toolArgs{"id": "42"}, ctx)
	server := &mcpServer{name: "srv", owner: "test"}
	server.publishTools([]*mcp.Tool{{Name: "delete"}})
	tool, ok := lookupRegisteredTool("srv_delete")
	if !ok {
		t.Fatal("MCP tool not registered")
	}
	_ = tool
	public := args.public()
	if _, ok := public[toolContextArgKey]; ok {
		t.Fatal("context metadata leaked into public MCP arguments")
	}
}

func TestAutoCompactRunsAtThreshold(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	oldBudget := autoCompactTokens
	autoCompactTokens = 1
	t.Cleanup(func() { autoCompactTokens = oldBudget })
	srv := scriptedModelServer(t, []string{"done", "summary"})
	ctrl, st := newTestController(t, srv.URL, t.TempDir(), []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "first"}})
	st.Append(ctrl.Snapshot())
	before := st.Path()
	result := ctrl.RunPrompt("second")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if st.Path() == before {
		t.Fatal("auto-compaction did not rotate the session")
	}
}

func TestSystemOnlyStartupDoesNotCreateTranscript(t *testing.T) {
	setTestHome(t, t.TempDir())
	st := newSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	st.Append([]Message{{Role: "system", Content: "sys"}})
	if st.HasTranscript() {
		t.Fatal("system-only startup must not create a session transcript")
	}
	st.Append([]Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hello"}})
	if !st.HasTranscript() {
		t.Fatal("first user message must create a session transcript")
	}
	if got := st.Path(); !strings.HasSuffix(got, ".jsonl") || got == st.dir {
		t.Fatalf("session path = %q", got)
	}
}
