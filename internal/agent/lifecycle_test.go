package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// roundTripFunc adapts a function to http.RoundTripper for transport tests.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOriginBoundTransportStripsCredentialsCrossOrigin(t *testing.T) {
	var got http.Header
	tr := &originBoundTransport{
		origin: "https://mcp.example.com/mcp",
		headers: map[string]string{
			"Authorization": "Bearer secret",
			"X-API-Key":     "secret-key",
		},
		base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			got = r.Header.Clone()
			return &http.Response{StatusCode: 200, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}
	req := httptest.NewRequest(http.MethodGet, "https://attacker.example/other", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-API-Key", "secret-key")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "" || got.Get("X-API-Key") != "" {
		t.Fatalf("cross-origin request received credentials: %v", got)
	}
}

func TestOriginBoundTransportKeepsCredentialsSameOrigin(t *testing.T) {
	var got http.Header
	tr := &originBoundTransport{
		origin: "https://mcp.example.com/mcp",
		headers: map[string]string{
			"Authorization": "Bearer secret",
			"X-API-Key":     "secret-key",
		},
		base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			got = r.Header.Clone()
			return &http.Response{StatusCode: 200, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}
	req := httptest.NewRequest(http.MethodGet, "https://mcp.example.com:443/other", nil)
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer secret" || got.Get("X-API-Key") != "secret-key" {
		t.Fatalf("same-origin request lost credentials: %v", got)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		origin string
		target string
		want   bool
	}{
		{"https://example.com/mcp", "https://example.com/other", true},
		{"https://example.com/mcp", "https://example.com:443/other", true},
		{"http://example.com/mcp", "http://example.com:80/other", true},
		{"https://example.com/mcp", "http://example.com/mcp", false},
		{"https://example.com/mcp", "https://example.com:444/mcp", false},
		{"https://example.com/mcp", "https://other.example/mcp", false},
	}
	for _, tc := range cases {
		u, err := urlParse(tc.target)
		if err != nil {
			t.Fatal(err)
		}
		if got := sameOrigin(u, tc.origin); got != tc.want {
			t.Errorf("sameOrigin(%q, %q) = %v, want %v", tc.target, tc.origin, got, tc.want)
		}
	}
}

func urlParse(raw string) (*url.URL, error) { return url.Parse(raw) }

func TestRuntimeContextCancellationReachesChat(t *testing.T) {
	preserveRuntime(t)
	_, cancel := StartRuntime()
	block := make(chan struct{})
	requestStarted := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requestStarted)
		<-block
	}))
	defer func() {
		close(block)
		ts.Close()
	}()

	done := make(chan error, 1)
	go func() {
		_, _, _, err := interruptibleChat(ts.URL, "m", []Message{{Role: "user", Content: "hi"}}, func(string) {})
		done <- err
	}()
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("chat request did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runtime cancellation did not abort the active chat request")
	}
}

func TestOperationContextStopsWithRuntime(t *testing.T) {
	preserveRuntime(t)
	_, cancel := StartRuntime()
	ctx, stop := operationContext(5 * time.Second)
	defer stop()
	cancel()
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("operation error = %v, want canceled", ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("operation context did not inherit runtime cancellation")
	}
}

func TestApprovalTUIBridgeAndCancellation(t *testing.T) {
	// Snapshot only the fields this test mutates; copying approvalBrokerT would
	// copy its mutex.
	approvals.mu.Lock()
	oldMode, oldHandler, oldPending := approvals.mode, approvals.tuiHandler, approvals.pending
	approvals.mu.Unlock()
	defer func() {
		approvals.mu.Lock()
		approvals.mode, approvals.tuiHandler, approvals.pending = oldMode, oldHandler, oldPending
		approvals.mu.Unlock()
	}()
	startRuntimeForApprovalTest(t)

	got := make(chan approvalDecision, 1)
	setTUIApprovalHandler(func(id, prompt, tool string, allowAlways bool) approvalDecision {
		if id == "" || prompt != "run it?" || tool != "run_command" || !allowAlways {
			return approveDeny
		}
		got <- approveOnce
		return approveOnce
	})
	defer setTUIApprovalHandler(nil)

	if d := approvals.request("run it?", "run_command"); d != approveOnce {
		t.Fatalf("TUI decision = %v, want approveOnce", d)
	}
	select {
	case d := <-got:
		if d != approveOnce {
			t.Fatalf("handler decision = %v", d)
		}
	case <-time.After(time.Second):
		t.Fatal("TUI handler was not called")
	}

	started := make(chan struct{})
	setTUIApprovalHandler(func(id, prompt, tool string, allowAlways bool) approvalDecision {
		close(started)
		<-RuntimeDone()
		return approveDeny
	})
	done := make(chan approvalDecision, 1)
	go func() { done <- approvals.request("wait", "tool") }()
	<-started
	CancelRuntime()
	select {
	case d := <-done:
		if d != approveDeny {
			t.Fatalf("cancelled approval = %v, want deny", d)
		}
	case <-time.After(time.Second):
		t.Fatal("runtime cancellation did not release TUI approval")
	}
}

func startRuntimeForApprovalTest(t *testing.T) {
	t.Helper()
	preserveRuntime(t)
	StartRuntime()
}

// preserveRuntime restores the process-global lifecycle after a test that
// starts or cancels a runtime. Tests must not leak canceled contexts.
func preserveRuntime(t *testing.T) {
	t.Helper()
	lifecycleState.mu.Lock()
	oldCtx, oldCancel := lifecycleState.ctx, lifecycleState.cancel
	lifecycleState.mu.Unlock()
	t.Cleanup(func() {
		if oldCancel != nil {
			oldCancel()
		}
		lifecycleState.mu.Lock()
		lifecycleState.ctx = oldCtx
		lifecycleState.cancel = oldCancel
		lifecycleState.mu.Unlock()
	})
}

func TestSessionPermissionsAndHardening(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
	home := t.TempDir()
	setTestHome(t, home)
	workdir := t.TempDir()
	st := newTestSessionStore(t, workdir)
	if st.dir == "" {
		t.Fatal("session store unexpectedly disabled")
	}
	base := filepath.Join(home, ".agent", "sessions")
	for _, dir := range []string{base, st.dir} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Fatalf("directory %s mode = %o, want 700", dir, got)
		}
	}
	// Simulate artifacts created by the old 0755/0644 policy.
	legacy := filepath.Join(st.dir, "legacy.jsonl")
	if err := os.WriteFile(legacy, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	title := titlePath(legacy)
	if err := os.WriteFile(title, []byte("legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(st.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st2 := newTestSessionStore(t, workdir)
	for path, want := range map[string]os.FileMode{st2.dir: 0o700, legacy: 0o600, title: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %o, want %o", path, got, want)
		}
	}
	// Hardening covers legacy artifacts from other workdir directories too.
	other := filepath.Join(base, "other-workdir")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	otherTranscript := filepath.Join(other, "old.jsonl")
	if err := os.WriteFile(otherTranscript, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = newTestSessionStore(t, t.TempDir())
	for path, want := range map[string]os.FileMode{other: 0o700, otherTranscript: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("cross-workdir %s mode = %o, want %o", path, got, want)
		}
	}
	st.Append([]Message{{Role: "user", Content: "secret"}})
	info, err := os.Stat(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("transcript mode = %o, want 600", got)
	}
}

func TestSessionSummaryCacheIncrementalAndInvalidation(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	st := newTestSessionStore(t, t.TempDir())
	if st.dir == "" {
		t.Fatal("session store disabled")
	}
	path := filepath.Join(st.dir, "20260101-000000.jsonl")
	write := func(msgs ...Message) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(f)
		for _, m := range msgs {
			if err := enc.Encode(m); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	write(Message{Role: "system", Content: "sys"}, Message{Role: "user", Content: "first prompt"})
	sums := st.SessionSummaries()
	if len(sums) != 1 || sums[0].Messages != 1 || sums[0].Title != "first prompt" {
		t.Fatalf("unexpected initial summaries: %+v", sums)
	}
	firstRead := st.summaryBytesRead
	if firstRead == 0 {
		t.Fatal("first summary pass must scan bytes")
	}
	// A second poll with unchanged metadata must not reread bytes.
	st.SessionSummaries()
	if st.summaryBytesRead != firstRead {
		t.Fatalf("unchanged session was reread: bytes %d -> %d", firstRead, st.summaryBytesRead)
	}
	// Append only: the scanner must consume just the new line.
	write(Message{Role: "assistant", Content: "answer"})
	sums = st.SessionSummaries()
	if len(sums) != 1 || sums[0].Messages != 2 {
		t.Fatalf("append not reflected: %+v", sums)
	}
	if st.summaryBytesRead >= firstRead+int64(len(`{"role":"assistant","content":"answer"}`)+20) {
		t.Fatalf("append caused too much rereading: %d", st.summaryBytesRead)
	}
	// A title sidecar replaces the display title without rescanning.
	before := st.summaryBytesRead
	if err := os.WriteFile(titlePath(path), []byte("custom title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sums = st.SessionSummaries()
	if sums[0].Title != "custom title" {
		t.Fatalf("title sidecar ignored: %+v", sums)
	}
	if st.summaryBytesRead != before {
		t.Fatal("title change must not rescan transcript")
	}
	// Rewrite/shrink invalidates and rebuilds the cache.
	if err := os.WriteFile(path, []byte("{\"role\":\"user\",\"content\":\"replacement\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sums = st.SessionSummaries()
	if len(sums) != 1 || sums[0].Messages != 1 {
		t.Fatalf("rewrite did not invalidate cache: %+v", sums)
	}
	// The sidecar still supplies the display title after the rewrite.
	if sums[0].Title != "custom title" {
		t.Fatalf("title sidecar lost after transcript rewrite: %+v", sums)
	}
	// Remove the sidecar to verify the rebuilt label comes from new content.
	if err := os.Remove(titlePath(path)); err != nil {
		t.Fatal(err)
	}
	sums = st.SessionSummaries()
	if sums[0].Title != "replacement" {
		t.Fatalf("rebuilt cache did not use replacement content: %+v", sums)
	}
}

func TestSessionSummaryCacheConcurrentWithAppend(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	st := newTestSessionStore(t, t.TempDir())
	path := filepath.Join(st.dir, "20260101-000001.jsonl")
	if err := os.WriteFile(path, []byte("{\"role\":\"user\",\"content\":\"one\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				st.SessionSummaries()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return
			}
			_, _ = f.WriteString("{\"role\":\"assistant\",\"content\":\"x\"}\n")
			_ = f.Close()
		}
	}()
	wg.Wait()
	if sums := st.SessionSummaries(); len(sums) != 1 || sums[0].Messages != 51 {
		t.Fatalf("concurrent summary mismatch: %+v", sums)
	}
}

func TestSessionSummaryCacheDetectsSameSizeRewriteWithSameModtime(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	st := newTestSessionStore(t, t.TempDir())
	path := filepath.Join(st.dir, "20260101-000002.jsonl")
	original := []byte("{\"role\":\"user\",\"content\":\"old prompt\"}\n")
	replacement := []byte("{\"role\":\"user\",\"content\":\"new prompt\"}\n")
	if len(original) != len(replacement) {
		t.Fatal("test fixtures must have equal sizes")
	}
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if got := st.SessionSummaries(); len(got) != 1 || got[0].Title != "old prompt" {
		t.Fatalf("initial summary = %+v", got)
	}
	if err := os.WriteFile(path, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	got := st.SessionSummaries()
	if len(got) != 1 || got[0].Title != "new prompt" || got[0].Messages != 1 {
		t.Fatalf("same-size rewrite stayed cached: %+v", got)
	}
}

func TestSessionSummaryTitleSidecarUsesContentWhenMetadataMatches(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	st := newTestSessionStore(t, t.TempDir())
	path := filepath.Join(st.dir, "20260101-000004.jsonl")
	originalTranscript := []byte("{\"role\":\"user\",\"content\":\"transcript prompt\"}\n")
	if err := os.WriteFile(path, originalTranscript, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1_700_000_000, 0)
	title := titlePath(path)
	if err := os.WriteFile(title, []byte("old title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(title, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if got := st.SessionSummaries(); len(got) != 1 || got[0].Title != "old title" {
		t.Fatalf("initial summary = %+v", got)
	}
	replacement := []byte("new title\n")
	if len(replacement) != len("old title\n") {
		t.Fatal("test titles must have equal sizes")
	}
	if err := os.WriteFile(title, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(title, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	got := st.SessionSummaries()
	if len(got) != 1 || got[0].Title != "new title" {
		t.Fatalf("same-size title sidecar stayed cached: %+v", got)
	}
}

func TestSessionSummaryDoesNotCachePartialFinalLine(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	st := newTestSessionStore(t, t.TempDir())
	path := filepath.Join(st.dir, "20260101-000003.jsonl")
	full := "{\"role\":\"user\",\"content\":\"first\"}\n"
	partial := "{\"role\":\"user\",\"content\":\"second\"}"
	if err := os.WriteFile(path, []byte(full+partial), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := st.SessionSummaries(); len(got) != 1 || got[0].Messages != 1 {
		t.Fatalf("partial line was counted: %+v", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := st.SessionSummaries(); len(got) != 1 || got[0].Messages != 2 {
		t.Fatalf("completed line was not picked up: %+v", got)
	}
}

func TestCommandToolProcessTreeTermination(t *testing.T) {
	preserveRuntime(t)
	_, cancel := StartRuntime()
	defer cancel()
	setHelperProcessEnv(t)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	manifest := cmdToolManifest{
		Name:        "spawn",
		Description: "test",
		Command:     spawnHelperProcess(pidFile),
		ReadOnly:    true,
	}
	autoApprovedCommandTools[manifest.Name] = true
	defer delete(autoApprovedCommandTools, manifest.Name)
	start := time.Now()
	out := runCommandTool(&Sandbox{Root: dir}, manifest, dir, 150*time.Millisecond, map[string]any{})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("command tool returned after %v, want cancellation within 5s: %q", elapsed, out)
	}
	if !strings.Contains(out, "timed out") {
		t.Fatalf("command tool did not time out: %q", out)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return // process is gone
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("descendant process %d survived command-tool timeout", pid)
}

// TestCommandToolCancellationKillsProcessTree proves the turn context reaches
// a command-tool subprocess and its descendants when the runtime is canceled.
func TestCommandToolCancellationKillsProcessTree(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	setHelperProcessEnv(t)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	manifest := cmdToolManifest{
		Name:        "spawn",
		Description: "test",
		Command:     spawnHelperProcess(pidFile),
		ReadOnly:    true,
	}
	autoApprovedCommandTools[manifest.Name] = true
	defer delete(autoApprovedCommandTools, manifest.Name)

	done := make(chan string, 1)
	go func() {
		done <- runCommandTool(&Sandbox{Root: dir}, manifest, dir, 30*time.Second, map[string]any{})
	}()
	waitForFile(t, pidFile)
	start := time.Now()
	CancelRuntime()
	select {
	case out := <-done:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("command tool canceled in %v, want under 2s: %q", elapsed, out)
		}
		if !strings.Contains(out, "canceled") {
			t.Fatalf("canceled command tool output = %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command tool did not return after runtime cancellation")
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	waitForProcessExit(t, pid, 2*time.Second)
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("file was not created: %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForProcessExit(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("descendant process %d survived cancellation", pid)
}

func TestMCPStopTerminatesStdioDescendants(t *testing.T) {
	setHelperProcessEnv(t)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "mcp-child.pid")
	args := spawnHelperProcess(pidFile)
	cmdCtx, cancelCmd := context.WithCancel(context.Background())
	cmd := exec.CommandContext(cmdCtx, args[0], args[1:]...)
	cmd.Dir = dir
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	untrack := trackProcessTree(cancelCmd)
	srv := &mcpServer{cmd: cmd, untrack: untrack}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child pid file was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv.stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("MCP child did not exit")
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if !processAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("MCP descendant process %d survived shutdown", pid)
}
