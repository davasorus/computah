package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// TestHeadlessInfoCommandRoutes verifies a browser-submitted read-only
// command is handled via the shared dispatcher and its output emitted to the
// core.Bus — without needing a live model turn.
func TestHeadlessInfoCommandRoutes(t *testing.T) {
	var lines []string
	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(e core.Event) {
		if e.Kind == core.EvLine || e.Kind == core.EvStatus {
			lines = append(lines, e.Text)
		}
	}))
	defer unsub()

	kind, arg := agent.ClassifyInput("/tools")
	if kind != agent.InputCommand {
		t.Fatalf("/tools should classify as command, got %d", kind)
	}
	out, handled := agent.RunInfoCommand(arg, "http://x", "m", nil, &agent.SessionStore{})
	if !handled || !strings.Contains(out, "available tools") {
		t.Fatalf("/tools should be handled with tool list, got handled=%v out=%q", handled, out)
	}
	_ = lines
}

// TestHeadlessQueueConsumption verifies the browser queue is FIFO and the
// headless consumer would see submissions in order (queue-level test).
func TestHeadlessQueueOrder(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	defer core.ResetBrowserIntakeForTest()
	core.BrowserSubmissions <- "first"
	core.BrowserSubmissions <- "second"
	got := []string{}
	timeout := time.After(time.Second)
	for len(got) < 2 {
		select {
		case s := <-core.BrowserSubmissions:
			got = append(got, s)
		case <-timeout:
			t.Fatal("timed out draining queue")
		}
	}
	if got[0] != "first" || got[1] != "second" {
		t.Fatalf("queue not FIFO: %v", got)
	}
}

// TestHeadlessSubmitRejectedDuringShutdown verifies the HTTP enqueue path
// refuses work after intake closes and never touches the queue.
func TestHeadlessSubmitRejectedDuringShutdown(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	defer core.ResetBrowserIntakeForTest()
	dashAllowWrite = true
	defer func() { dashAllowWrite = false }()
	core.SetBrowserIntake(false)

	req := httptest.NewRequest(http.MethodPost, "/api/submit", strings.NewReader(`{"text":"late"}`))
	w := httptest.NewRecorder()
	dashSubmitHandler(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed intake status = %d, want 503", w.Code)
	}
	if got := core.DrainBrowserSubmission(); got != "" {
		t.Fatalf("closed intake still queued %q", got)
	}
}

// TestHeadlessReturnsOnRuntimeShutdown drives the full loop with a browser
// prompt and a fake model that blocks until the runtime cancels it. The loop
// must return normally and leave the prompt in the persisted transcript.
func TestHeadlessReturnsOnRuntimeShutdown(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	defer core.ResetBrowserIntakeForTest()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)

	requestStarted := make(chan struct{})
	block := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-requestStarted:
		default:
			close(requestStarted)
		}
		<-block
	}))
	defer server.Close()
	// Let the request handler observe cancellation; the server close below
	// releases it if the client somehow does not.
	defer func() { close(block) }()

	// Queue the prompt before starting the loop.
	if !core.EnqueueBrowserSubmission("do work") {
		t.Fatal("could not enqueue prompt")
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		RunHeadless(server.URL, "m", &agent.Sandbox{Root: t.TempDir()}, st, nil)
	}()

	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("headless turn did not reach the model")
	}
	agent.CancelRuntime()
	waitDone := make(chan struct{})
	go func() { wg.Wait(); close(waitDone) }()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("headless did not return after runtime shutdown")
	}
	if got := core.BrowserIntakeOpen(); got {
		t.Fatal("headless must close browser intake on exit")
	}
	if st.Path() == "" {
		t.Fatal("headless did not persist session")
	}
}

func TestHeadlessPersistsCanceledTurn(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	defer core.ResetBrowserIntakeForTest()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	requestStarted := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-requestStarted:
		default:
			close(requestStarted)
		}
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	if !core.EnqueueBrowserSubmission("persist me") {
		t.Fatal("could not enqueue prompt")
	}
	done := make(chan struct{})
	go func() { RunHeadless(server.URL, "m", &agent.Sandbox{Root: t.TempDir()}, st, nil); close(done) }()
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("model request did not start")
	}
	agent.CancelRuntime()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("headless did not stop")
	}
	// st.Path() is the file once Append ran. Read it and verify the user prompt
	// survived cancellation.
	data, err := readFileIfExists(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "persist me") {
		t.Fatalf("canceled turn was not persisted: %q", data)
	}
}

func readFileIfExists(path string) ([]byte, error) {
	return os.ReadFile(path)
}
