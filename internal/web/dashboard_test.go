package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

func TestDashboardFanOutAndRing(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}}
	// Pre-load ring, then connect: a new client should get the backfill.
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "old-1"})
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "old-2"})
	c := d.addClient()
	got := []string{}
	for i := 0; i < 2; i++ {
		select {
		case e := <-c.ch:
			got = append(got, e.Text)
		case <-time.After(time.Second):
			t.Fatal("expected backfill event")
		}
	}
	if got[0] != "old-1" || got[1] != "old-2" {
		t.Fatalf("ring backfill wrong: %v", got)
	}
	// Live event after connect reaches the client.
	d.OnEvent(core.Event{Kind: core.EvToolCall, Tool: "read_file", Text: "x"})
	select {
	case e := <-c.ch:
		if e.Tool != "read_file" {
			t.Fatalf("live event wrong: %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("expected live event")
	}
	d.removeClient(c)
	if len(d.clients) != 0 {
		t.Fatal("client not removed")
	}
}

func TestDashboardRingCap(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}}
	for i := 0; i < dashRingSize+50; i++ {
		d.OnEvent(core.Event{Kind: core.EvLine, Text: "x"})
	}
	if len(d.ring) != dashRingSize {
		t.Fatalf("ring must cap at %d, got %d", dashRingSize, len(d.ring))
	}
}

func TestDashStateEndpoint(t *testing.T) {
	agent.SetTodos([]agent.TodoItem{{Text: "wire dashboard", Done: true}, {Text: "build TUI", Done: false}})
	defer func() { agent.SetTodos(nil) }()
	req := httptest.NewRequest("GET", "/api/state", nil)
	w := httptest.NewRecorder()
	dashStateHandler(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("state must be valid JSON: %v", err)
	}
	td, _ := body["todos"].([]any)
	if len(td) != 2 {
		t.Fatalf("expected 2 todos in state, got %d", len(td))
	}
	if _, ok := body["stats"]; !ok {
		t.Fatal("state must include stats")
	}
}

func TestDashSSEStreamDeliversEmittedEvent(t *testing.T) {
	// End-to-end: a core.Bus emit reaches the SSE HTTP response body.
	// Fresh core.Bus + dashboard so we don't entangle the global subscribers.
	localDash := &dashboard{clients: map[*dashClient]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Mimic dashEventsHandler but against localDash.
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		c := localDash.addClient()
		defer localDash.removeClient(c)
		for {
			select {
			case <-r.Context().Done():
				return
			case e := <-c.ch:
				data, _ := json.Marshal(map[string]any{"kind": e.Kind, "text": e.Text, "tool": e.Tool})
				w.Write([]byte("event: " + string(e.Kind) + "\ndata: " + string(data) + "\n\n"))
				flusher.Flush()
				return // one event is enough for the test
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	// Emit after a beat so the client is subscribed.
	go func() {
		time.Sleep(100 * time.Millisecond)
		localDash.OnEvent(core.Event{Kind: core.EvToolCall, Tool: "grep", Text: "pat"})
	}()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	got := string(buf[:n])
	if !strings.Contains(got, "event: tool_call") || !strings.Contains(got, "grep") {
		t.Fatalf("SSE stream did not carry the emitted event: %q", got)
	}
}

func TestBoundedEventPreservesUTF8AndMarksTruncation(t *testing.T) {
	long := strings.Repeat("a", maxEventText-1) + "é" + strings.Repeat("b", 100)
	e := boundedEvent(core.Event{Kind: core.EvLine, Text: long, Meta: map[string]string{"keep": "yes"}})
	if len(e.Text) > maxEventText+len("…[truncated]") {
		t.Fatalf("bounded text too long: %d", len(e.Text))
	}
	if !strings.HasSuffix(e.Text, "…[truncated]") {
		t.Fatalf("bounded text missing marker: %q", e.Text[len(e.Text)-20:])
	}
	if e.Meta["keep"] != "yes" || e.Meta["truncated"] != "1" {
		t.Fatalf("metadata not preserved/marked: %+v", e.Meta)
	}
	if !utf8.ValidString(e.Text) {
		t.Fatal("bounded text must remain valid UTF-8")
	}
	short := core.Event{Text: "short"}
	if got := boundedEvent(short); got.Text != "short" || got.Meta != nil {
		t.Fatalf("short event must not change: %+v", got)
	}
}

func TestDashboardDropCounterIncrementsForSlowClient(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}}
	c := &dashClient{ch: make(chan core.Event), done: make(chan struct{})}
	d.clients[c] = true
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "drop me"})
	if got := d.DropCount(); got != 1 {
		t.Fatalf("drop count = %d, want 1", got)
	}
	select {
	case <-c.ch:
		t.Fatal("unbuffered slow client must not receive the event")
	default:
	}
}

func TestDashStateIncludesDropCounter(t *testing.T) {
	old := dash
	dash = &dashboard{clients: map[*dashClient]bool{}, dropped: 7}
	t.Cleanup(func() { dash = old })
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	w := httptest.NewRecorder()
	dashStateHandler(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("state must be valid JSON: %v", err)
	}
	if got := body["dropped_events"]; got != float64(7) {
		t.Fatalf("dropped_events = %v, want 7", got)
	}
}

func TestDashSSEDisconnectUnderEventLoad(t *testing.T) {
	dash.mu.Lock()
	oldClients, oldRing := dash.clients, dash.ring
	dash.clients = map[*dashClient]bool{}
	dash.ring = nil
	dash.mu.Unlock()
	defer func() {
		dash.mu.Lock()
		dash.clients, dash.ring = oldClients, oldRing
		dash.mu.Unlock()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	w := &flushRecorder{header: make(http.Header), flush: make(chan struct{}, 1024)}
	done := make(chan struct{})
	go func() {
		dashEventsHandler(w, req)
		close(done)
	}()

	stopProducers := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; ; j++ {
				select {
				case <-stopProducers:
					return
				default:
					dash.OnEvent(core.Event{Kind: core.EvLine, Text: "event", Meta: map[string]string{"producer": string(rune('0' + id)), "n": string(rune(j%26 + 'a'))}})
				}
			}
		}(i)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE handler did not return after client disconnect")
	}
	close(stopProducers)
	waitCh := make(chan struct{})
	go func() { wg.Wait(); close(waitCh) }()
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE producers blocked after disconnect")
	}
	dash.mu.Lock()
	remaining := len(dash.clients)
	dash.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("SSE client remained registered after disconnect: %d", remaining)
	}
}

// flushRecorder is a minimal ResponseWriter for disconnect tests. It accepts
// writes without a network connection and records flushes.
type flushRecorder struct {
	header http.Header
	flush  chan struct{}
}

func (r *flushRecorder) Header() http.Header         { return r.header }
func (r *flushRecorder) Write(p []byte) (int, error) { return len(p), nil }
func (r *flushRecorder) WriteHeader(int)             {}
func (r *flushRecorder) Flush() {
	select {
	case r.flush <- struct{}{}:
	default:
	}
}
func TestServeAddrResolution(t *testing.T) {
	// The -serve normalization logic (mirrors main.go).
	norm := func(s string) string {
		addr := s
		if addr == "" || addr == "on" || addr == "true" {
			addr = "127.0.0.1:7777"
		} else if !strings.Contains(addr, ":") {
			addr = ":" + addr
		}
		return addr
	}
	cases := map[string]string{
		"":             "127.0.0.1:7777",
		"on":           "127.0.0.1:7777",
		"true":         "127.0.0.1:7777",
		"7777":         ":7777",
		":9090":        ":9090",
		"8080":         ":8080",
		"0.0.0.0:7777": "0.0.0.0:7777",
	}
	for in, want := range cases {
		if got := norm(in); got != want {
			t.Fatalf("norm(%q)=%q want %q", in, got, want)
		}
	}
}

func TestDashSubmitDisabledByDefault(t *testing.T) {
	dashAllowWrite = false
	req := httptest.NewRequest("POST", "/api/submit", strings.NewReader(`{"text":"hi"}`))
	w := httptest.NewRecorder()
	dashSubmitHandler(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only dashboard must reject submits, got %d", w.Code)
	}
}

func TestDashSubmitEnqueuesWhenEnabled(t *testing.T) {
	dashAllowWrite = true
	defer func() { dashAllowWrite = false }()
	// drain any stale queue entries
	for len(core.BrowserSubmissions) > 0 {
		<-core.BrowserSubmissions
	}
	req := httptest.NewRequest("POST", "/api/submit", strings.NewReader(`{"text":"do the thing"}`))
	w := httptest.NewRecorder()
	dashSubmitHandler(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("enabled dashboard must accept submits, got %d: %s", w.Code, w.Body.String())
	}
	got := core.DrainBrowserSubmission()
	if got != "do the thing" {
		t.Fatalf("submission not enqueued: %q", got)
	}
	// queue now empty → drain returns ""
	if core.DrainBrowserSubmission() != "" {
		t.Fatal("drain should return empty when queue is empty")
	}
}

func TestDashSubmitRejectsBadBody(t *testing.T) {
	dashAllowWrite = true
	defer func() { dashAllowWrite = false }()
	req := httptest.NewRequest("POST", "/api/submit", strings.NewReader(`{"text":""}`))
	w := httptest.NewRecorder()
	dashSubmitHandler(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty text must be rejected, got %d", w.Code)
	}
}
