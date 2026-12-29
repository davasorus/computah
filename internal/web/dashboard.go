// Web dashboard — a read-only live view of the agent, served over HTTP.
//
// Step 2 of the front-end plan. The dashboard is a second subscriber to the
// event core.Bus (stdout is the first): every event the terminal renders is also
// pushed to any connected browser over Server-Sent Events. Enable with
// -serve (defaults to :7777) or -serve :PORT.
//
// Design: this is an instrument panel, not a webpage. Dark, monospace,
// dense — it mirrors what you watch in the terminal but makes it reachable
// from another machine on the LAN. The live transcript is the centerpiece;
// a stats strip and a todo rail frame it. Read-only by design: it observes,
// it does not drive the agent (driving stays in the terminal/TUI).
//
// Implementation is stdlib net/http + SSE, no framework — the idiomatic
// choice for a small embedded status server. SSE (not websockets) because
// the data flow is one-directional (server→browser) and SSE reconnects
// itself and rides plain HTTP.
//
// Security: non-loopback bindings require a shared-secret token (SetDashToken).
// All responses include security headers (CSP, X-Content-Type-Options).
// POST endpoints verify CSRF tokens to prevent cross-site request forgery.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// dashClient is one connected browser (one SSE stream). The hub never
// closes ch: removal signals done, and the producer selects on done before
// sending. That avoids a send-on-closed-channel race during disconnects.
type dashClient struct {
	ch   chan dashEvent
	done chan struct{}
}

// dashEvent carries a monotonic sequence number. The browser sends the last
// sequence it received on reconnect so the hub can replay only the gap
// instead of repeating the whole feed (WEB-2).
type dashEvent struct {
	Seq   uint64
	Event core.Event
}

// dashboard is the SSE hub: a core.Bus subscriber that fans events out to every
// connected browser.
type dashboard struct {
	mu        sync.Mutex
	clients   map[*dashClient]bool
	ring      []dashEvent          // recent durable events replayed to new connections
	latest    map[string]dashEvent // latest transient state (spinner, busy, state)
	seq       uint64
	startSeq  uint64 // first sequence of the current session generation
	sessionID uint64
	dropped   uint64 // events dropped because a browser could not keep up
}

const dashRingSize = 500

// maxEventText bounds a single event's text payload. Large outputs (tool
// results, diffs) must not sit in browser memory or consume the ring.
const maxEventText = 32 << 10

// boundedEvent truncates oversized event text while preserving valid UTF-8.
func boundedEvent(e core.Event) core.Event {
	if len(e.Text) > maxEventText {
		n := maxEventText
		for n > 0 && !utf8.ValidString(e.Text[:n]) {
			n--
		}
		e.Text = e.Text[:n] + "…[truncated]"
		meta := make(map[string]string)
		for k, v := range e.Meta {
			meta[k] = v
		}
		meta["truncated"] = "1"
		e.Meta = meta
	}
	return e
}

var dash = &dashboard{clients: map[*dashClient]bool{}, latest: map[string]dashEvent{}}

// transientKey classifies events that must not consume ring slots. The
// latest value is enough for a new browser; storing 10 spinner frames per
// second would evict real transcript events in under a minute (WEB-3).
func transientKey(e core.Event) (string, bool) {
	switch e.Kind {
	case core.EvOverwrite:
		return "overwrite:" + e.Key, true
	case core.EvThinking:
		return "thinking", true
	case core.EvState:
		return "state", true
	}
	return "", false
}

// OnEvent receives every bus event. Durable events go to the replay ring.
// Transient state keeps only its newest value. A session generation change
// clears the old session before new state arrives, so a browser never mixes
// two sessions (WEB-3, WEB-7).
func (d *dashboard) OnEvent(e core.Event) {
	e = boundedEvent(e)
	d.mu.Lock()
	d.seq++
	resetClients := false
	if e.Kind == core.EvState {
		if generation := stateSessionID(e); generation > 0 && generation != d.sessionID {
			if d.sessionID != 0 {
				d.ring = nil
				d.latest = make(map[string]dashEvent)
				resetClients = true
			}
			d.sessionID = generation
			d.startSeq = d.seq
		}
	}
	de := dashEvent{Seq: d.seq, Event: e}
	if key, transient := transientKey(e); transient {
		d.latest[key] = de
	} else {
		d.ring = append(d.ring, de)
		if len(d.ring) > dashRingSize {
			d.ring = d.ring[len(d.ring)-dashRingSize:]
		}
	}
	d.mu.Unlock()

	if resetClients {
		d.broadcast(dashEvent{Seq: de.Seq, Event: core.Event{Kind: core.EventKind("reset")}})
	}
	d.broadcast(de)
}

func (d *dashboard) broadcast(de dashEvent) {
	d.mu.Lock()
	clients := make([]*dashClient, 0, len(d.clients))
	for c := range d.clients {
		clients = append(clients, c)
	}
	d.mu.Unlock()
	for _, c := range clients {
		select {
		case <-c.done:
			continue
		default:
		}
		select {
		case c.ch <- de:
		case <-c.done:
		default: // slow client — drop rather than block the emit path
			d.mu.Lock()
			d.dropped++
			d.mu.Unlock()
		}
	}
}

// stateSessionID extracts the session generation from an EvState payload.
func stateSessionID(e core.Event) uint64 {
	if e.Meta == nil {
		return 0
	}
	var state struct {
		SessionID uint64 `json:"session_generation"`
	}
	if json.Unmarshal([]byte(e.Meta["json"]), &state) != nil {
		return 0
	}
	return state.SessionID
}

// DropCount reports events dropped for slow browser clients.
func (d *dashboard) DropCount() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dropped
}

// addClient attaches a browser and seeds it with history. lastSeq is the
// highest sequence the browser already has (0 on a fresh page). A non-zero
// lastSeq that predates the retained ring asks the browser to reset its
// view before the replay, because the missing events cannot be reconstructed.
func (d *dashboard) addClient(lastSeq uint64) *dashClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := &dashClient{
		ch:   make(chan dashEvent, len(d.ring)+len(d.latest)+64),
		done: make(chan struct{}),
	}
	reset := false
	if lastSeq > 0 {
		oldest := uint64(0)
		if len(d.ring) > 0 {
			oldest = d.ring[0].Seq
		}
		// A sequence from another process, or one older than the retained
		// ring, cannot be resumed. Clear the browser and replay everything
		// we still have.
		reset = lastSeq > d.seq ||
			(d.startSeq > 0 && lastSeq < d.startSeq) ||
			(oldest > 0 && lastSeq < oldest-1)
		if reset {
			c.ch <- dashEvent{Seq: lastSeq, Event: core.Event{Kind: core.EventKind("reset")}}
		}
	}
	// Fresh clients replay everything. Resuming clients replay only the
	// events after their last sequence, in sequence order.
	replay := make([]dashEvent, 0, len(d.ring)+len(d.latest))
	if reset || lastSeq == 0 {
		replay = append(replay, d.ring...)
		for _, e := range d.latest {
			replay = append(replay, e)
		}
	} else {
		for _, e := range d.ring {
			if e.Seq > lastSeq {
				replay = append(replay, e)
			}
		}
		for _, e := range d.latest {
			if e.Seq > lastSeq {
				replay = append(replay, e)
			}
		}
	}
	sort.Slice(replay, func(i, j int) bool { return replay[i].Seq < replay[j].Seq })
	for _, e := range replay {
		c.ch <- e
	}
	d.clients[c] = true // register last so live events follow the backfill
	return c
}

func (d *dashboard) removeClient(c *dashClient) {
	d.mu.Lock()
	if _, ok := d.clients[c]; ok {
		delete(d.clients, c)
		close(c.done)
	}
	d.mu.Unlock()
}

// isLoopback reports whether addr refers to a loopback address. Unspecified
// addresses (0.0.0.0 / ::) bind every interface, so they are NOT loopback:
// they are reachable from the LAN and must require a token.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkToken verifies the dashboard token. Every request requires it,
// including loopback reads: a browser page on the same machine can issue
// loopback requests, so the network location alone is not an authentication
// boundary. Comparison is constant-time to avoid leaking the token through
// timing. Returns an error string if auth fails.
func checkToken(r *http.Request) string {
	if dashToken == "" {
		return "unauthorized"
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		token = r.Header.Get("X-Dash-Token")
	}
	if token == "" {
		if cookie, err := r.Cookie(dashCookieName); err == nil {
			token = cookie.Value
		}
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(dashToken)) != 1 {
		return "unauthorized"
	}
	return ""
}

// validRequestHost rejects DNS-rebinding requests. A hostile name can resolve
// to 127.0.0.1, but browsers preserve that name in the Host header. Only an
// explicit loopback name, an IP literal, or a configured --allowed-host is
// accepted (WEB-8).
func validRequestHost(r *http.Request) bool {
	host := r.Host
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		// Accept a bare IP or bracketed IPv6 literal without a port.
		host = strings.TrimPrefix(host, "[")
		host = strings.TrimSuffix(host, "]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if net.ParseIP(host) != nil {
		return true
	}
	dashAllowedMu.RLock()
	ok := dashAllowedHosts[strings.ToLower(host)]
	dashAllowedMu.RUnlock()
	return ok
}

// validMutationOrigin rejects cross-site browser requests. Non-browser clients
// (no Origin header) are allowed; their token and CSRF headers must still be
// valid. Browsers must send an origin whose host matches the request Host.
func validMutationOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// checkCSRF verifies the CSRF token in the request header. Returns an error
// string if the check fails, or "" if valid.
func checkCSRF(r *http.Request) string {
	// Mutations use JSON and send the token in a header. Do not call FormValue:
	// it parses the body and conflicts with the JSON decoder in the handler.
	csrf := r.Header.Get("X-CSRF-Token")
	if csrf == "" {
		return "missing csrf token"
	}
	expected := generateCSRF()
	if subtle.ConstantTimeCompare([]byte(csrf), []byte(expected)) != 1 {
		return "invalid csrf token"
	}
	return ""
}

// generateCSRF returns the per-process CSRF token embedded in the page.
func generateCSRF() string {
	return fmt.Sprintf("%x", dashCSRFKey[:16]) // 16-byte hex token
}

// dashboardHandler wraps mux with security headers and the dashboard auth
// policy. It is separate from StartDashboard so tests can exercise the policy
// without binding a socket.
func dashboardHandler(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")

		// Reject DNS-rebinding requests before any auth decision. A hostile
		// hostname can resolve to loopback, but the browser still sends the
		// attacker's hostname in Host.
		if !validRequestHost(r) {
			writeJSONError(w, http.StatusForbidden, "invalid host")
			return
		}

		mutationPath := r.URL.Path == "/api/submit" || r.URL.Path == "/api/approve" ||
			r.URL.Path == "/api/cancel" || r.URL.Path == "/api/control"
		if mutationPath && r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		mutation := mutationPath && r.Method == http.MethodPost

		// A link with ?token= exchanges the query token for an HttpOnly cookie
		// and redirects to a clean URL. Handle the exchange before the general
		// auth gate so a wrong token is rejected instead of silently falling
		// back to the login page with a 200 (WEB-1).
		if r.URL.Path == "/" && r.Method == http.MethodGet {
			if token := r.URL.Query().Get("token"); token != "" {
				if subtle.ConstantTimeCompare([]byte(token), []byte(dashToken)) != 1 {
					http.Error(w, "invalid token", http.StatusUnauthorized)
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:     dashCookieName,
					Value:    token,
					Path:     "/",
					HttpOnly: true,
					Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
					SameSite: http.SameSiteStrictMode,
				})
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}

		// All dashboard requests require the token. Loopback is not an auth
		// boundary: browser pages can target localhost, and Host/Origin checks
		// alone cannot prove that a request came from the dashboard UI.
		if checkToken(r) != "" {
			if r.URL.Path == "/" {
				// For the page itself, show a token prompt.
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = fmt.Fprint(w, `<html><body><h3>Dashboard requires authentication</h3>
					<p>Pass the token via the <code>?token=</code> query parameter.</p>
					<form method="get"><input name="token" placeholder="token"><button>Submit</button></form>
					</body></html>`)
				return
			}
			if isSSE(r) {
				w.Header().Set("Content-Type", "text/event-stream")
			} else {
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}

		if mutation {
			if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "application/json") {
				writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
			if !validMutationOrigin(r) {
				writeJSONError(w, http.StatusForbidden, "cross-origin request rejected")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxMutationBody)
			if csrfErr := checkCSRF(r); csrfErr != "" {
				writeJSONError(w, http.StatusForbidden, csrfErr)
				return
			}
			if (r.URL.Path == "/api/cancel" || r.URL.Path == "/api/control") &&
				subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Dash-Control")), []byte(dashControlToken)) != 1 {
				writeJSONError(w, http.StatusForbidden, "invalid control token")
				return
			}
		}

		mux.ServeHTTP(w, r)
	})
}

// StartDashboard subscribes to the core.Bus and serves the dashboard on
// addr. It binds synchronously: a bind failure is returned to the caller so
// a headless run can exit instead of waiting forever (WEB-4).
func StartDashboard(addr string) error {
	if err := initDashCSRFKey(); err != nil {
		return fmt.Errorf("cannot initialize CSRF key: %w", err)
	}

	// Fail closed: a non-loopback listener requires an explicitly configured
	// token. For loopback, generate a per-process token so the dashboard is
	// always authenticated; a local browser page cannot be trusted merely
	// because it can reach loopback.
	if !isLoopback(addr) && dashToken == "" {
		return fmt.Errorf("refusing to bind non-loopback (%s) without --dash-token", addr)
	}
	generated := dashToken == ""
	if !ensureDashToken() {
		return fmt.Errorf("cannot generate a session token")
	}
	if !ensureDashControlToken() {
		return fmt.Errorf("cannot generate a control token")
	}

	core.Bus.Subscribe(dash)

	mux := dashboardMux()
	wrapped := dashboardHandler(mux)

	srv := &http.Server{
		Addr:              addr,
		Handler:           wrapped,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	mode := "read-only"
	if dashAllowWrite {
		mode = "read-write"
	}
	core.EmitStatus("dashboard: serving on http://" + addr + " (" + mode + ")")
	link := "http://" + addr + "/?token=" + dashToken
	if generated {
		core.EmitStatus("dashboard: open " + link)
	}
	if dashOpenBrowser {
		openDashboardURL(link)
	}
	dashServerMu.Lock()
	dashServer = srv
	dashServerMu.Unlock()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			core.EmitError("dashboard: " + err.Error())
		}
	}()
	return nil
}

// ShutdownDashboard stops the running dashboard, if any. Headless mode calls
// it on exit so the socket and SSE clients are released (WEB-4).
func ShutdownDashboard() {
	dashServerMu.Lock()
	srv := dashServer
	dashServer = nil
	dashServerMu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

var dashServerMu sync.Mutex
var dashServer *http.Server

// dashControlToken is a per-process secret embedded only in the
// authenticated page. Control endpoints require it in addition to the
// dashboard token, so a leaked read token cannot drive the session (WEB-5).
var dashControlToken string

func ensureDashControlToken() bool {
	if dashControlToken != "" {
		return true
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return false
	}
	dashControlToken = hex.EncodeToString(b[:])
	return true
}

func dashboardMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", dashIndexHandler)
	mux.HandleFunc("/dashboard.js", dashJSHandler)
	for _, asset := range []string{"render.js", "approval.js", "sessions.js", "stream.js"} {
		name := asset
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			dashAssetHandler(w, r, name)
		})
	}
	mux.HandleFunc("/events", dashEventsHandler)
	mux.HandleFunc("/api/state", dashStateHandler)
	mux.HandleFunc("/api/sessions", dashSessionsHandler)
	mux.HandleFunc("/api/session", dashSessionHandler)
	mux.HandleFunc("/api/submit", dashSubmitHandler)
	mux.HandleFunc("/api/approve", dashApproveHandler)
	mux.HandleFunc("/api/cancel", dashCancelHandler)
	mux.HandleFunc("/api/control", dashControlHandler)
	return mux
}

// isSSE checks if the request expects an SSE response.
func isSSE(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
}

const dashCookieName = "computah_dash"

// dashAllowedHosts holds extra host names accepted for reverse-proxy use.
// It is configured with --allowed-host (WEB-8).
var dashAllowedHosts = map[string]bool{}
var dashAllowedMu sync.RWMutex

// SetAllowedHosts permits the given host names in addition to loopback and
// IP literals. It is intended for a TLS reverse proxy that preserves Host.
func SetAllowedHosts(hosts []string) {
	dashAllowedMu.Lock()
	defer dashAllowedMu.Unlock()
	dashAllowedHosts = make(map[string]bool, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			dashAllowedHosts[h] = true
		}
	}
}

// maxMutationBody bounds POST bodies so a client cannot exhaust memory.
const maxMutationBody = 64 << 10 // 64 KiB

// writeJSONError writes a JSON error response with the given status.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// dashEventsHandler is the SSE stream: pushes every core.Bus event to the browser.
func dashEventsHandler(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// EventSource sends Last-Event-ID on reconnect. Resume from that
	// sequence instead of replaying the whole feed (WEB-2).
	lastSeq := uint64(0)
	if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		_, _ = fmt.Sscanf(raw, "%d", &lastSeq)
	}
	if q := r.URL.Query().Get("last"); q != "" && lastSeq == 0 {
		_, _ = fmt.Sscanf(q, "%d", &lastSeq)
	}

	c := dash.addClient(lastSeq)
	defer dash.removeClient(c)

	// Keep-alive ticker so proxies don't close an idle stream.
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case de := <-c.ch:
			e := de.Event
			payload := map[string]any{
				"kind": e.Kind,
				"text": e.Text,
				"tool": e.Tool,
				"meta": e.Meta,
				"key":  e.Key,
				"seq":  de.Seq,
				"time": e.Time.Format("15:04:05"),
			}
			if len(e.Diff) > 0 {
				payload["diff"] = e.Diff
			}
			data, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", de.Seq, e.Kind, data)
			flusher.Flush()
		}
	}
}

// dashStateHandler returns a JSON snapshot (stats + todos). It also carries
// the controller's current state so the rail stays correct even if a state
// event was missed while disconnected (WEB-3).
func dashStateHandler(w http.ResponseWriter, r *http.Request) {
	snap := agent.Stats()
	ctrl := agent.ActiveController()
	if ctrl != nil {
		snap = agent.StatsForSession(ctrl.Session())
	}
	st := map[string]any{
		"requests":     snap.Requests,
		"prompt_tk":    snap.PromptTk,
		"gen_tk":       snap.GenTk,
		"think_tk":     snap.ThinkTk,
		"last_ttfb_ms": snap.LastTTFBms,
	}

	td := agent.Todos()
	cur := agent.CurrentDashboardState()
	if ctrl != nil {
		td = agent.TodosForSession(ctrl.Session())
	}

	body := map[string]any{
		"stats": st, "todos": td, "can_submit": dashAllowWrite,
		"dropped_events": dash.DropCount(),
		"busy":           cur.Busy,
		"model":          cur.Model,
	}
	body["session_generation"] = cur.Generation
	if cur.Approval != nil {
		body["approval"] = map[string]any{
			"id":           cur.Approval.ID,
			"prompt":       cur.Approval.Prompt,
			"tool":         cur.Approval.Tool,
			"allow_always": cur.Approval.AllowAlways,
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// dashSessionsHandler returns the list of persisted sessions for the running
// agent's working directory (newest first) — the data for the session browser.
func dashSessionsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	store := agent.ActiveSessionStore()
	if store == nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}, "available": false})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sessions":  store.SessionSummaries(),
		"available": true,
	})
}

// dashSessionHandler returns the transcript of one session (by ?name=) as a
// list of {role, content} messages for display in the browser.
func dashSessionHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, `{"error":"name required"}`, http.StatusBadRequest)
		return
	}
	store := agent.ActiveSessionStore()
	if store == nil {
		http.Error(w, `{"error":"session persistence unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	msgs, err := store.SessionTranscript(name)
	if err != nil {
		http.Error(w, `{"error":`+jsonString(err.Error())+`}`, http.StatusBadRequest)
		return
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		// The browser is a transcript view. Do not render tool output as an
		// assistant answer; keep the role so each message gets the right
		// container and tool calls stay visible (WEB-7).
		calls := make([]map[string]string, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			calls = append(calls, map[string]string{
				"id":        tc.ID,
				"name":      tc.Function.Name,
				"arguments": tc.Function.Arguments,
			})
		}
		entry := map[string]any{"role": m.Role, "content": m.Content}
		if len(calls) > 0 {
			entry["tool_calls"] = calls
		}
		if m.ToolCallID != "" {
			entry["tool_call_id"] = m.ToolCallID
		}
		out = append(out, entry)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "messages": out})
}

// jsonString safely encodes s as a JSON string literal (with quotes).
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// dashSubmitHandler accepts a browser-submitted prompt (POST /api/submit,
// body: {"text": "..."}) and enqueues it. Read-only-by-default dashboards
// stay read-only unless -serve-write is set (see startDashboard).
func dashSubmitHandler(w http.ResponseWriter, r *http.Request) {
	if !dashAllowWrite {
		http.Error(w, "dashboard is read-only (start with --write to enable submissions)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Text) == "" {
		http.Error(w, "expected {\"text\": \"...\"}", http.StatusBadRequest)
		return
	}
	if !core.BrowserIntakeOpen() {
		http.Error(w, "dashboard is shutting down", http.StatusServiceUnavailable)
		return
	}
	if core.EnqueueBrowserSubmission(body.Text) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"queued":true}`))
	} else if !core.BrowserIntakeOpen() {
		http.Error(w, "dashboard is shutting down", http.StatusServiceUnavailable)
	} else {
		http.Error(w, "submission queue full", http.StatusServiceUnavailable)
	}
}

// dashAllowWrite gates browser submissions (off unless -serve-write).
var dashAllowWrite bool

// SetDashWrite enables or disables browser prompt submissions (the cmd layer
// wires this to Options.SetDashWrite).
func SetDashWrite(allow bool) { dashAllowWrite = allow }

// SetOpenBrowser controls whether the dashboard opens the user's browser
// after a successful bind (WEB-1).
var dashOpenBrowser bool

func SetOpenBrowser(open bool) { dashOpenBrowser = open }

func openDashboardURL(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		core.EmitError("dashboard: cannot open browser: " + err.Error())
		return
	}
	_ = cmd.Process.Release()
}

// dashToken is the shared-secret token for dashboard authentication.
// SetDashToken installs the user-provided token; StartDashboard generates a
// per-process token when none is configured so mutation endpoints are never
// unauthenticated, even on loopback.
var dashToken string

// SetDashToken sets the shared-secret token for the dashboard.
// When empty, StartDashboard generates a random per-process token.
func SetDashToken(t string) { dashToken = t }

// dashCSRFKey is the per-process secret used to generate CSRF tokens.
var dashCSRFKey [32]byte

// initDashCSRFKey initializes the CSRF key from crypto/rand at startup.
// It returns an error rather than falling back to a predictable key: a
// predictable key makes CSRF protection meaningless, so startup fails closed.
func initDashCSRFKey() error {
	_, err := rand.Read(dashCSRFKey[:])
	return err
}

// ensureDashToken generates a random dashboard token when the user did not
// configure one. It returns false if secure random generation fails.
func ensureDashToken() bool {
	if dashToken != "" {
		return true
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return false
	}
	dashToken = hex.EncodeToString(b[:])
	return true
}

// dashCancelHandler interrupts the active turn without stopping the
// process (WEB-5). It is a dedicated endpoint: browser prompt text is never
// interpreted as a slash command.
func dashCancelHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !dashAllowWrite {
		writeJSONError(w, http.StatusForbidden, "dashboard is read-only")
		return
	}
	cancelled := agent.CancelActiveOperation()
	core.EmitState(agent.CurrentDashboardState())
	writeJSON(w, map[string]any{"cancelled": cancelled})
}

// dashControlHandler runs a non-prompt session operation (WEB-5). The
// allowlist is deliberately narrow: no arbitrary command text and no shell.
func dashControlHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !dashAllowWrite {
		writeJSONError(w, http.StatusForbidden, "dashboard is read-only")
		return
	}
	var body struct {
		Action string `json:"action"`
		Model  string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "expected {\"action\":...}")
		return
	}
	switch body.Action {
	case "compact":
		out, err := agent.CompactActiveSession()
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "output": out})
	case "new_session":
		if err := agent.StartNewSession(); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	case "model":
		if err := agent.SetActiveModel(body.Model); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		c := agent.ActiveController()
		model := ""
		if c != nil {
			model = c.Model()
		}
		writeJSON(w, map[string]any{"ok": true, "model": model})
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown action")
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// dashApproveHandler receives an approval decision from the browser
// (POST /api/approve, body {"id":"...","decision":"once|always|deny"}) and
// delivers it to the waiting broker.
func dashApproveHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		http.Error(w, "expected {\"id\":..,\"decision\":..}", http.StatusBadRequest)
		return
	}
	var d agent.ApprovalDecision
	switch body.Decision {
	case "once":
		d = agent.ApproveOnce
	case "always":
		d = agent.ApproveAlways
	default:
		d = agent.ApproveDeny
	}
	switch agent.SubmitWebApproval(body.ID, d) {
	case agent.ApprovalAccepted:
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	case agent.ApprovalAlwaysForbidden:
		http.Error(w, `{"error":"this action cannot be always approved"}`, http.StatusBadRequest)
	default:
		http.Error(w, "no matching pending approval (already answered?)", http.StatusConflict)
	}
}

// dashIndexHandler serves the dashboard page. The script and style are static
// assets; per-process secrets are exposed only through meta tags on this
// authenticated document, never interpolated into JavaScript.
func dashIndexHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	html := strings.NewReplacer(
		"%CSRF_TOKEN%", html.EscapeString(generateCSRF()),
		"%DASH_CONTROL_TOKEN%", html.EscapeString(dashControlToken),
		"%DASH_TOKEN%", html.EscapeString(dashToken),
		"%DASH_TOKEN_URL%", url.QueryEscape(dashToken),
	).Replace(dashHTML)
	_, _ = fmt.Fprint(w, html)
}

// Keeping script out of the HTML lets the CSP forbid inline script entirely.
func dashJSHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprint(w, dashJS)
}
