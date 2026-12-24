package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpHelperState controls one stdio helper process. The helper reads it at
// startup, so a test can change the tool list before the supervisor restarts
// the process.
type mcpHelperState struct {
	Tools          []string `json:"tools"`
	StartedFile    string   `json:"started_file,omitempty"`
	PIDFile        string   `json:"pid_file,omitempty"`
	ExitAfterCalls int      `json:"exit_after_calls,omitempty"`
}

func writeMCPHelperState(t *testing.T, path string, st mcpHelperState) {
	t.Helper()
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// runMCPServerHelper is the child entry point for stdio reconnect tests. It
// is intentionally tiny: one real SDK server, configurable tools, and an
// optional exit after a number of calls.
func runMCPServerHelper(args []string) {
	if len(args) < 1 {
		os.Exit(2)
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		os.Exit(3)
	}
	var st mcpHelperState
	if json.Unmarshal(data, &st) != nil {
		os.Exit(4)
	}
	if st.PIDFile != "" {
		if err := os.WriteFile(st.PIDFile, []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
			os.Exit(5)
		}
	}
	if st.StartedFile != "" {
		f, err := os.OpenFile(st.StartedFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(6)
		}
		_, _ = fmt.Fprintln(f, os.Getpid())
		_ = f.Close()
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "stdio-helper", Version: "1.0"}, nil)
	calls := 0
	for _, name := range st.Tools {
		name := name
		mcp.AddTool(srv, &mcp.Tool{Name: name, Description: "helper tool " + name},
			func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
				calls++
				if st.ExitAfterCalls > 0 && calls >= st.ExitAfterCalls {
					go func() {
						time.Sleep(50 * time.Millisecond)
						os.Exit(0)
					}()
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello from " + name}}}, nil, nil
			})
	}
	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
}

func stdioHelperConfig(t *testing.T, statePath string) MCPServerConfig {
	t.Helper()
	return MCPServerConfig{
		Command: os.Args[0],
		Args:    helperProcessArgs("mcpserver", statePath)[1:],
		Env:     map[string]string{helperProcessEnv: "1"},
		// The helper tools are test fixtures; allow calls without prompts.
		AutoApprove: true,
	}
}

func preserveMCPReconnect(t *testing.T) {
	t.Helper()
	oldBase, oldMax, oldTries := mcpReconnectBaseDelay, mcpReconnectMaxDelay, mcpReconnectMaxTries
	mcpReconnectBaseDelay = 20 * time.Millisecond
	mcpReconnectMaxDelay = 80 * time.Millisecond
	mcpReconnectMaxTries = 4
	t.Cleanup(func() {
		mcpReconnectBaseDelay, mcpReconnectMaxDelay, mcpReconnectMaxTries = oldBase, oldMax, oldTries
	})
}

func waitForMCPTool(t *testing.T, name string, timeout time.Duration) Tool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if tool, ok := lookupRegisteredTool(name); ok {
			return tool
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("tool %s was not registered within %s", name, timeout)
	return Tool{}
}

func waitForNoMCPTool(t *testing.T, name string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, ok := lookupRegisteredTool(name); !ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("tool %s was still registered after %s", name, timeout)
}

func waitForMCPPIDChange(t *testing.T, path string, old int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var pid int
			if _, err := fmt.Sscan(string(data), &pid); err == nil && pid != 0 && pid != old {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("MCP helper pid did not change from %d", old)
	return 0
}

func readMCPHelperPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var pid int
			if _, err := fmt.Sscan(string(data), &pid); err == nil && pid != 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("MCP helper pid file was not written")
	return 0
}

func TestMCPStdioReconnectReplacesStaleTools(t *testing.T) {
	preserveMCPReconnect(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath})

	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	if _, ok := lookupRegisteredTool("svc_alpha"); !ok {
		t.Fatal("initial tool was not registered")
	}
	oldPID := readMCPHelperPID(t, pidPath)

	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"beta"}, PIDFile: pidPath})
	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}

	newPID := waitForMCPPIDChange(t, pidPath, oldPID, 10*time.Second)
	if newPID == oldPID {
		t.Fatal("reconnect did not start a new process")
	}
	waitForNoMCPTool(t, "svc_alpha", 10*time.Second)
	tool := waitForMCPTool(t, "svc_beta", 10*time.Second)
	out := tool.Handler(&Sandbox{Root: dir}, toolArgs{})
	if out != "hello from beta" {
		t.Fatalf("reconnected tool returned %q", out)
	}
}

func TestMCPFailedReconnectKeepsPreviousTools(t *testing.T) {
	preserveMCPReconnect(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	startedPath := filepath.Join(dir, "started")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath, StartedFile: startedPath})

	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	oldPID := readMCPHelperPID(t, pidPath)

	// Remove the helper state so the next process exits before the MCP
	// handshake. The failed attempt must not erase the healthy tools.
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(startedPath); err == nil && len(data) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // let at least one failed retry finish
	if _, ok := lookupRegisteredTool("svc_alpha"); !ok {
		t.Fatal("failed reconnect erased a previously healthy tool")
	}

	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"gamma"}, PIDFile: pidPath})
	tool := waitForMCPTool(t, "svc_gamma", 10*time.Second)
	if out := tool.Handler(&Sandbox{Root: dir}, toolArgs{}); out != "hello from gamma" {
		t.Fatalf("recovered tool returned %q", out)
	}
	waitForNoMCPTool(t, "svc_alpha", 5*time.Second)
}

func TestMCPToolCallAfterExhaustedRetriesWakesReconnect(t *testing.T) {
	preserveMCPReconnect(t)
	mcpReconnectMaxTries = 1
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath})

	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	oldPID := readMCPHelperPID(t, pidPath)

	// Prevent reconnects until the test makes the server available again.
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"delta"}, PIDFile: pidPath})
	// The supervisor exhausts its one allowed attempt and sleeps. Calling
	// the stale tool must fail and wake it for a fresh attempt.
	time.Sleep(250 * time.Millisecond)
	if out := srv.callTool("alpha", nil); !strings.HasPrefix(out, "ERROR") {
		t.Fatalf("disconnected call must report an error, got %q", out)
	}
	tool := waitForMCPTool(t, "svc_delta", 10*time.Second)
	if out := tool.Handler(&Sandbox{Root: dir}, toolArgs{}); out != "hello from delta" {
		t.Fatalf("woken reconnect registered a broken tool: %q", out)
	}
}

func TestMCPStopDuringReconnectDoesNotLeakProcesses(t *testing.T) {
	preserveMCPReconnect(t)
	mcpReconnectBaseDelay = 100 * time.Millisecond
	mcpReconnectMaxDelay = 200 * time.Millisecond
	mcpReconnectMaxTries = 100
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	startedPath := filepath.Join(dir, "started")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath, StartedFile: startedPath})

	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	oldPID := readMCPHelperPID(t, pidPath)

	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond) // supervisor is between failed attempts
	srv.stop()

	data, err := os.ReadFile(startedPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range splitNonEmptyLines(string(data)) {
		var pid int
		if _, err := fmt.Sscan(line, &pid); err != nil || pid == 0 {
			continue
		}
		deadline := time.Now().Add(2 * time.Second)
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatalf("MCP helper process %d survived shutdown", pid)
		}
	}
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func TestMCPHTTPToolCallFailureReconnectsSession(t *testing.T) {
	preserveMCPReconnect(t)
	var failSSE atomic.Bool
	var resumeGETs atomic.Int32
	var initializeCalls atomic.Int32
	current := buildTestMCPServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return current
	}, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Last-Event-ID") != "" {
			resumeGETs.Add(1)
			http.Error(w, "resume unsupported", http.StatusBadGateway)
			return
		}
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var msg struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(body, &msg) == nil {
				switch msg.Method {
				case "initialize":
					initializeCalls.Add(1)
				case "tools/call":
					if failSSE.Load() {
						w.Header().Set("Content-Type", "text/event-stream")
						w.WriteHeader(http.StatusOK)
						_, _ = io.WriteString(w, "id: tool-call-1\n\n")
						if f, ok := w.(http.Flusher); ok {
							f.Flush()
						}
						return
					}
				}
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer ts.Close()
	// MaxRetries=0 must stop the SDK from reconnecting the interrupted SSE
	// stream. Any GET carrying Last-Event-ID here is a second, uncoordinated
	// reconnect loop.
	srv := newMCPServer("vault", MCPServerConfig{URL: ts.URL, NoPrefix: true, AutoApprove: true})
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	oldSession, oldGeneration := srv.currentSession()
	if oldSession == nil {
		t.Fatal("initial HTTP session is nil")
	}
	if _, ok := lookupRegisteredTool("vault_patch"); !ok {
		t.Fatal("initial HTTP tool was not registered")
	}
	if got := initializeCalls.Load(); got != 1 {
		t.Fatalf("initialize calls after connect = %d, want 1", got)
	}

	failSSE.Store(true)
	callDone := make(chan string, 1)
	go func() { callDone <- srv.callTool("vault_patch", map[string]any{"path": "bad.md"}) }()
	select {
	case out := <-callDone:
		if !strings.HasPrefix(out, "ERROR") {
			t.Fatalf("interrupted SSE tool call should report an error, got %q", out)
		}
	case <-time.After(5 * time.Second):
		srv.stop()
		t.Fatal("interrupted SSE tool call did not return after connection failure")
	}
	failSSE.Store(false)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		newSession, generation := srv.currentSession()
		if newSession != nil && newSession != oldSession && generation != oldGeneration {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	newSession, newGeneration := srv.currentSession()
	if newSession == nil || newSession == oldSession || newGeneration == oldGeneration {
		t.Fatalf("supervisor did not replace the failed HTTP session: old=%p/%d new=%p/%d", oldSession, oldGeneration, newSession, newGeneration)
	}
	if got := resumeGETs.Load(); got != 0 {
		t.Fatalf("SDK made %d SSE resume attempt(s); supervisor must own reconnects", got)
	}
	if got := initializeCalls.Load(); got != 2 {
		t.Fatalf("initialize calls after one supervised reconnect = %d, want 2", got)
	}
	out := lookupAndCall(t, "vault_patch", map[string]any{"path": "new.md"})
	if !strings.Contains(out, "did vault_patch new.md") {
		t.Fatalf("tool call on replacement HTTP session returned %q", out)
	}
}

func TestMCPHTTPRestartReconnectsAndReplacesTools(t *testing.T) {
	preserveMCPReconnect(t)
	var mu sync.Mutex
	current := buildTestMCPServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		mu.Lock()
		defer mu.Unlock()
		return current
	}, nil)

	// Own the listener so the test can restart the service on the same
	// address. A real HTTP restart invalidates the SDK session id.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ts := httptest.NewUnstartedServer(handler)
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	defer ts.Close()

	srv := newMCPServer("vault", MCPServerConfig{URL: ts.URL, NoPrefix: true, AutoApprove: true})
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	if _, ok := lookupRegisteredTool("vault_patch"); !ok {
		t.Fatal("initial HTTP tool was not registered")
	}

	replacement := buildTestMCPServer()
	mcp.AddTool(replacement, &mcp.Tool{Name: "vault_extra", Description: "new tool"},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "extra"}}}, nil, nil
		})
	mu.Lock()
	current = replacement
	mu.Unlock()
	ts.Close()

	// Calls while the listener is down fail and wake the supervisor.
	if out := srv.callTool("vault_patch", map[string]any{"path": "n.md"}); !strings.HasPrefix(out, "ERROR") {
		t.Fatalf("call with a dead HTTP listener should fail, got %q", out)
	}

	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	ts = httptest.NewUnstartedServer(handler)
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	defer ts.Close()

	waitForMCPTool(t, "vault_extra", 10*time.Second)
	out := lookupAndCall(t, "vault_patch", map[string]any{"path": "new.md"})
	if !strings.Contains(out, "did vault_patch new.md") {
		t.Fatalf("reconnected HTTP tool returned %q", out)
	}
}

func lookupAndCall(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	tool, ok := lookupRegisteredTool(name)
	if !ok {
		t.Fatalf("tool %s not registered", name)
	}
	return tool.Handler(&Sandbox{Root: t.TempDir()}, toolArgs(args))
}

func TestMCPRegistryReplaceIsOwnerScoped(t *testing.T) {
	saved := SnapshotRegistry()
	defer RestoreRegistry(saved)
	preserveReadOnlyTools(t)
	registerTools(Tool{Name: "shared", Desc: "builtin"})
	replaceOwnedTools("mcp:a", []Tool{{Name: "shared", Desc: "a"}, {Name: "a_only"}}, map[string]bool{"a_only": true})
	replaceOwnedTools("mcp:b", []Tool{{Name: "shared", Desc: "b"}, {Name: "b_only"}}, map[string]bool{})
	unregisterOwnedTools("mcp:a")
	if _, ok := lookupRegisteredTool("a_only"); ok {
		t.Fatal("owner-scoped removal left a removed tool behind")
	}
	if got, ok := lookupRegisteredTool("shared"); !ok || got.Desc != "builtin" {
		t.Fatalf("owner-scoped removal changed another owner's tool: %+v, %v", got, ok)
	}
	if _, ok := lookupRegisteredTool("b_only"); !ok {
		t.Fatal("other owner's tool was removed")
	}
	unregisterOwnedTools("mcp:b")
	unregisterOwnedTools("")
	if _, ok := lookupRegisteredTool("shared"); ok {
		t.Fatal("removing empty owner must remove unowned tools")
	}
}

func preserveReadOnlyTools(t *testing.T) {
	t.Helper()
	registryMu.Lock()
	old := readOnlyTools
	readOnlyTools = map[string]bool{}
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		readOnlyTools = old
		registryMu.Unlock()
	})
}

// TestMCPPublishToolsCollisionKeepsOwnerClassification proves a no_prefix
// MCP server cannot steal a name owned by a built-in, command tool, or another
// MCP server, and cannot clear that owner's read-only classification.
func TestMCPPublishToolsCollisionKeepsOwnerClassification(t *testing.T) {
	saved := SnapshotRegistry()
	defer RestoreRegistry(saved)
	preserveReadOnlyTools(t)

	registerTools(Tool{Name: "shared", Desc: "builtin"})
	setToolReadOnly("shared", true)
	other := newMCPServer("other", MCPServerConfig{NoPrefix: true, AutoApprove: true})
	other.publishTools([]*mcp.Tool{{Name: "other_only", Description: "other"}})
	setToolReadOnly("other_only", true)

	srv := newMCPServer("collider", MCPServerConfig{NoPrefix: true, AutoApprove: true})
	srv.publishTools([]*mcp.Tool{
		{Name: "shared", Description: "must not replace built-in"},
		{Name: "other_only", Description: "must not replace other MCP"},
		{Name: "fresh", Description: "must be published"},
	})

	if got, ok := lookupRegisteredTool("shared"); !ok || got.Desc != "builtin" {
		t.Fatalf("MCP collision replaced a built-in: %+v, %v", got, ok)
	}
	if got, ok := lookupRegisteredTool("other_only"); !ok || got.Desc != "other" {
		t.Fatalf("MCP collision replaced another server's tool: %+v, %v", got, ok)
	}
	if !toolIsReadOnly("shared") || !toolIsReadOnly("other_only") {
		t.Fatal("MCP collision cleared another owner's read-only classification")
	}
	if _, ok := lookupRegisteredTool("fresh"); !ok {
		t.Fatal("non-conflicting MCP tool was not published")
	}
	if toolIsReadOnly("fresh") {
		t.Fatal("unclassified MCP tool must not inherit read-only state")
	}
	other.stop()
	if _, ok := lookupRegisteredTool("other_only"); ok {
		t.Fatal("other owner's tool was not removed")
	}
	if got, ok := lookupRegisteredTool("shared"); !ok || got.Desc != "builtin" {
		t.Fatalf("removing other owner damaged built-in: %+v, %v", got, ok)
	}
}

// TestMCPStaleReconnectWakeDoesNotReplaceSession verifies that a failure from
// an old session cannot force the supervisor to reconnect a healthy session.
func TestMCPStaleReconnectWakeDoesNotReplaceSession(t *testing.T) {
	preserveMCPReconnect(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath})

	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	defer srv.stop()
	oldSession, oldGeneration := srv.currentSession()
	if oldSession == nil {
		t.Fatal("initial session is nil")
	}
	oldPID := readMCPHelperPID(t, pidPath)

	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"beta"}, PIDFile: pidPath})
	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	newPID := waitForMCPPIDChange(t, pidPath, oldPID, 10*time.Second)
	waitForMCPTool(t, "svc_beta", 10*time.Second)
	newSession, newGeneration := srv.currentSession()
	if newSession == nil || newGeneration == oldGeneration {
		t.Fatalf("reconnect did not publish a new generation: old=%d new=%d", oldGeneration, newGeneration)
	}

	// Replay a failure observed for the old session. It must be ignored.
	srv.requestReconnect(oldSession, oldGeneration)
	if srv.reconnectPendingNow() {
		t.Fatal("stale session failure created a reconnect request")
	}
	select {
	case <-srv.wakeCh:
		t.Fatal("stale session failure woke the supervisor")
	default:
	}
	if got, _ := srv.currentSession(); got != newSession {
		t.Fatal("stale failure replaced the healthy session")
	}
	if !processAlive(newPID) {
		t.Fatal("stale failure killed the replacement process")
	}
	// A current-session request must still wake the supervisor and cause a
	// supervised reconnect.
	srv.requestReconnect(newSession, newGeneration)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, generation := srv.currentSession()
		if generation != newGeneration {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("current-session failure did not trigger a reconnect")
}

func mcpBlockConfig(t *testing.T, pidFile, childPIDFile string) MCPServerConfig {
	t.Helper()
	return MCPServerConfig{
		Command: os.Args[0],
		Args:    helperProcessArgs("mcpblock")[1:],
		Env: map[string]string{
			helperProcessEnv:           "1",
			"MCP_BLOCK_PID_FILE":       pidFile,
			"MCP_BLOCK_CHILD_PID_FILE": childPIDFile,
		},
	}
}

func waitForPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pid := readPIDFile(path); pid != 0 {
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s was not written", path)
	return 0
}

func readPIDFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid := 0
	if _, err := fmt.Sscan(strings.TrimSpace(string(data)), &pid); err != nil {
		return 0
	}
	return pid
}

// TestMCPStopCancelsInflightHandshake verifies stop cancels a blocked initial
// connect, kills the stdio process tree, and leaves no tools registered.
func TestMCPStopCancelsInflightHandshake(t *testing.T) {
	preserveMCPReconnect(t)
	preserveRuntime(t)
	_, cancel := StartRuntime()
	t.Cleanup(cancel)
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "mcp.pid")
	childPath := filepath.Join(dir, "child.pid")
	srv := newMCPServer("blocked", mcpBlockConfig(t, pidPath, childPath))

	connectDone := make(chan error, 1)
	go func() { _, err := srv.connect(); connectDone <- err }()
	parentPID := waitForPIDFile(t, pidPath, 5*time.Second)
	childPID := waitForPIDFile(t, childPath, 5*time.Second)
	go srv.supervise(false)

	stopped := make(chan struct{})
	go func() { srv.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not finish while the handshake was blocked")
	}
	select {
	case err := <-connectDone:
		if err == nil {
			t.Fatal("blocked connect must not publish a session")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("connect did not return after stop")
	}
	assertProcessGone(t, parentPID)
	assertProcessGone(t, childPID)
	if _, ok := lookupRegisteredTool("blocked_alpha"); ok {
		t.Fatal("shutdown left MCP tools registered")
	}
}

// TestMCPStopCancelsSupervisorRetry verifies stop cancels a reconnect attempt
// that is still waiting for the MCP handshake.
func TestMCPStopCancelsSupervisorRetry(t *testing.T) {
	preserveMCPReconnect(t)
	preserveRuntime(t)
	_, cancel := StartRuntime()
	t.Cleanup(cancel)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	pidPath := filepath.Join(dir, "pid")
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath})
	srv := newMCPServer("svc", stdioHelperConfig(t, statePath))
	if _, err := srv.connect(); err != nil {
		t.Fatal(err)
	}
	go srv.supervise(true)
	oldPID := readMCPHelperPID(t, pidPath)

	// Replace the helper with a process that never completes the handshake.
	writeMCPHelperState(t, statePath, mcpHelperState{Tools: []string{"alpha"}, PIDFile: pidPath})
	_ = os.Remove(statePath)
	blockedPIDPath := filepath.Join(dir, "blocked.pid")
	blockedChildPath := filepath.Join(dir, "blocked-child.pid")
	t.Setenv("MCP_BLOCK_PID_FILE", blockedPIDPath)
	t.Setenv("MCP_BLOCK_CHILD_PID_FILE", blockedChildPath)
	srv.setConfig(mcpBlockConfig(t, blockedPIDPath, blockedChildPath))

	proc, err := os.FindProcess(oldPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	blockedPID := waitForPIDFile(t, blockedPIDPath, 5*time.Second)
	blockedChild := waitForPIDFile(t, blockedChildPath, 5*time.Second)

	stopped := make(chan struct{})
	go func() { srv.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not finish while a reconnect was blocked")
	}
	assertProcessGone(t, blockedPID)
	assertProcessGone(t, blockedChild)
	if _, ok := lookupRegisteredTool("svc_alpha"); ok {
		t.Fatal("stop left stale MCP tools registered")
	}
}

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if processAlive(pid) {
		t.Fatalf("process %d survived MCP shutdown", pid)
	}
}
