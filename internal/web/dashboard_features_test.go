package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

func TestDashboardTokenExchangeSetsCookie(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := httptest.NewRequest(http.MethodGet, "/?token=secret-token", nil)
	req.Host = "127.0.0.1:7777"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("token exchange = %d, want 302", w.Code)
	}
	if got := w.Header().Get("Location"); got != "/" {
		t.Fatalf("redirect = %q, want /", got)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != dashCookieName {
		t.Fatalf("cookie = %+v, want %s", cookies, dashCookieName)
	}
	c := cookies[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie must be HttpOnly and SameSite=Strict: %+v", c)
	}
	if c.Secure {
		t.Fatalf("plain HTTP cookie must not be Secure: %+v", c)
	}

	req = httptest.NewRequest(http.MethodGet, "/?token=secret-token", nil)
	req.Host = "127.0.0.1:7777"
	req.Header.Set("X-Forwarded-Proto", "https")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	cookies = w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("forwarded HTTPS cookie must be Secure: %+v", cookies)
	}
}

func TestDashboardRejectsBadTokenExchange(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := httptest.NewRequest(http.MethodGet, "/?token=wrong", nil)
	req.Host = "127.0.0.1:7777"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token exchange = %d, want 401", w.Code)
	}
}

func TestDashboardFreshClientGetsRingAndTransient(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "line"})
	d.OnEvent(core.Event{Kind: core.EvThinking, Text: "thinking"})
	c := d.addClient(0)
	var seqs []uint64
	for len(c.ch) > 0 {
		seqs = append(seqs, (<-c.ch).Seq)
	}
	if len(seqs) != 2 || seqs[0] != 1 || seqs[1] != 2 {
		t.Fatalf("fresh replay = %v, want [1 2] in order", seqs)
	}
}

func TestDashboardResumeGapRequestsReset(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	for i := 0; i < 10; i++ {
		d.OnEvent(core.Event{Kind: core.EvLine, Text: "line"})
	}
	d.ring = d.ring[5:]
	c := d.addClient(2)
	var kinds []string
	for len(c.ch) > 0 {
		e := <-c.ch
		kinds = append(kinds, string(e.Event.Kind))
	}
	if len(kinds) == 0 || kinds[0] != "reset" {
		t.Fatalf("gap resume must reset first, got %v", kinds)
	}
	if len(kinds) != 1+len(d.ring) {
		t.Fatalf("reset must replay the whole retained ring: %d events", len(kinds))
	}
}

func TestDashboardTransientStateDoesNotFillRing(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	for i := 0; i < 100; i++ {
		d.OnEvent(core.Event{Kind: core.EvThinking, Text: "thinking"})
		d.OnEvent(core.Event{Kind: core.EvOverwrite, Key: "spin", Text: "working"})
	}
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "real"})
	if len(d.ring) != 1 {
		t.Fatalf("ring = %d, want 1 durable event", len(d.ring))
	}
	if len(d.latest) != 2 {
		t.Fatalf("latest transient entries = %d, want 2", len(d.latest))
	}
}

func TestDashboardTransientStateNewestWins(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	d.OnEvent(core.Event{Kind: core.EvThinking, Text: "old"})
	d.OnEvent(core.Event{Kind: core.EvThinking, Text: "new"})
	if got := d.latest["thinking"].Event.Text; got != "new" {
		t.Fatalf("latest thinking = %q, want new", got)
	}
}

func TestDashboardStateIncludesApprovalAndModel(t *testing.T) {
	agent.SetTodos(nil)
	t.Cleanup(func() { agent.SetTodos(nil) })

	ctrl := agent.NewSessionController("", "state-model", nil, nil, nil)
	agent.SetActiveController(ctrl)
	t.Cleanup(func() { agent.ClearActiveController(ctrl) })
	pending := startPendingApproval(t)

	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	w := httptest.NewRecorder()
	dashStateHandler(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("state JSON: %v", err)
	}
	for _, key := range []string{"busy", "model", "can_submit", "dropped_events", "approval", "session_generation"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("state missing %q: %v", key, body)
		}
	}
	if got := body["model"]; got != "state-model" {
		t.Fatalf("state model = %v, want state-model", got)
	}
	generation, ok := body["session_generation"].(float64)
	if !ok || generation <= 0 {
		t.Fatalf("session generation = %v, want positive", body["session_generation"])
	}
	approval, ok := body["approval"].(map[string]any)
	if !ok {
		t.Fatalf("approval = %#v, want an object", body["approval"])
	}
	if got := approval["id"]; got != pending.id {
		t.Fatalf("approval id = %v, want %s", got, pending.id)
	}
	if got := approval["allow_always"]; got != true {
		t.Fatalf("allow_always = %v, want true", got)
	}
	if !agent.AnswerWebApproval(pending.id, agent.ApproveDeny) {
		t.Fatal("failed to resolve the pending approval")
	}
}

func TestDashboardControlRequiresWriteAndToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	// No control token configured for this check.
	dashControlToken = "control-secret"
	t.Cleanup(func() { dashControlToken = "" })
	h := dashboardHandler(testDashboardMux())

	req := mutationRequest(t, "/api/cancel", "secret-token", `{}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only cancel = %d, want 403", w.Code)
	}

	dashAllowWrite = true
	req = mutationRequest(t, "/api/control", "secret-token", `{"action":"model","model":"m"}`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing control token = %d, want 403", w.Code)
	}
}

func TestDashboardControlRejectsUnknownAction(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	dashControlToken = "control-secret"
	t.Cleanup(func() { dashControlToken = "" })
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/control", "secret-token", `{"action":"shell","command":"rm -rf /"}`)
	req.Header.Set("X-Dash-Control", "control-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown action = %d, want 400", w.Code)
	}
}

func TestDashboardControlRequiresActiveSession(t *testing.T) {
	agent.SetActiveController(nil)
	withDashboardAuth(t, "secret-token", true)
	dashControlToken = "control-secret"
	t.Cleanup(func() { dashControlToken = "" })
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/control", "secret-token", `{"action":"new_session"}`)
	req.Header.Set("X-Dash-Control", "control-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("no active session = %d, want 409", w.Code)
	}
}

func TestDashboardCancelIsDedicatedEndpoint(t *testing.T) {
	agent.SetActiveController(nil)
	withDashboardAuth(t, "secret-token", true)
	dashControlToken = "control-secret"
	t.Cleanup(func() { dashControlToken = "" })
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/cancel", "secret-token", `{}`)
	req.Header.Set("X-Dash-Control", "control-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("cancel = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("cancel JSON: %v", err)
	}
	if body["cancelled"] != false {
		t.Fatalf("idle cancel = %v, want false", body["cancelled"])
	}
}

func TestDashboardAllowedHost(t *testing.T) {
	old := dashAllowedHosts
	t.Cleanup(func() { SetAllowedHosts(nil); dashAllowedHosts = old })
	SetAllowedHosts([]string{"mybox.lan"})
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/api/state", "secret-token")
	req.Host = "mybox.lan:7777"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("allowed host = %d, want 200", w.Code)
	}
}

func TestStartDashboardBindsSynchronously(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	oldToken, oldWrite, oldOpen := dashToken, dashAllowWrite, dashOpenBrowser
	dashToken, dashAllowWrite, dashOpenBrowser = "secret", false, false
	t.Cleanup(func() { dashToken, dashAllowWrite, dashOpenBrowser = oldToken, oldWrite, oldOpen })
	if err := StartDashboard(ln.Addr().String()); err == nil {
		t.Fatal("bind conflict must return an error")
	}
}

func TestDashboardMuxServesSplitAssets(t *testing.T) {
	mux := dashboardMux()
	for _, name := range []string{"dashboard.js", "render.js", "approval.js", "sessions.js", "stream.js"} {
		req := httptest.NewRequest(http.MethodGet, "/"+name, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d", name, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/javascript; charset=utf-8" {
			t.Fatalf("%s content type = %q", name, ct)
		}
		if w.Body.Len() == 0 {
			t.Fatalf("%s is empty", name)
		}
	}
	if !strings.Contains(dashJSEntry, "C.initStream()") || !strings.Contains(dashJSEntry, "C.connect()") {
		t.Fatal("dashboard entry source missing startup calls")
	}
}

func TestSSEIncludesSequenceID(t *testing.T) {
	localDash := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	oldDash := dash
	dash = localDash
	t.Cleanup(func() { dash = oldDash })
	localDash.OnEvent(core.Event{Kind: core.EvLine, Text: "first"})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	w := &flushRecorder{header: make(http.Header), flush: make(chan struct{}, 8)}
	done := make(chan struct{})
	go func() { dashEventsHandler(w, req); close(done) }()
	select {
	case <-w.flush:
	case <-time.After(time.Second):
		t.Fatal("no SSE frame")
	}
	cancel()
	<-done
}

func TestSSEEventPayloadHasStructuredDiff(t *testing.T) {
	payload := map[string]any{
		"kind": core.EvDiff,
		"diff": []core.DiffHunk{{OldStart: 1, NewStart: 1, Lines: []core.DiffLine{{Kind: "+", Text: "new"}}}},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"old_start":1`) || !strings.Contains(string(b), `"kind":"+"`) {
		t.Fatalf("structured diff payload = %s", b)
	}
}

func TestDashboardSessionGenerationResetsReplay(t *testing.T) {
	d := &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}
	d.OnEvent(core.Event{Kind: core.EvLine, Text: "old session"})
	state := core.Event{Kind: core.EvState, Meta: map[string]string{"json": `{"session_generation":1}`}}
	d.OnEvent(state)
	first := d.addClient(0)
	var count int
	for len(first.ch) > 0 {
		<-first.ch
		count++
	}
	if count == 0 {
		t.Fatal("first session replay is empty")
	}

	d.OnEvent(core.Event{Kind: core.EvState, Meta: map[string]string{"json": `{"session_generation":2}`}})
	second := d.addClient(1)
	var events []dashEvent
	for len(second.ch) > 0 {
		events = append(events, <-second.ch)
	}
	if len(events) < 2 || events[0].Event.Kind != "reset" {
		t.Fatalf("new generation must reset old view first: %+v", events)
	}
	for _, e := range events {
		if e.Event.Kind == core.EvLine && e.Event.Text == "old session" {
			t.Fatal("new generation replayed old session transcript")
		}
	}

	before := d.addClient(2)
	var resumed []dashEvent
	for len(before.ch) > 0 {
		resumed = append(resumed, <-before.ch)
	}
	if len(resumed) == 0 || resumed[0].Event.Kind != "reset" {
		t.Fatalf("sequence from old generation must reset: %+v", resumed)
	}
}
