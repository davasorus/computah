package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func testDashboardMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", dashIndexHandler)
	mux.HandleFunc("/dashboard.js", dashJSHandler)
	for _, asset := range []string{"render.js", "approval.js", "sessions.js", "stream.js"} {
		name := asset
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			dashAssetHandler(w, r, name)
		})
	}
	mux.HandleFunc("/api/state", dashStateHandler)
	mux.HandleFunc("/api/submit", dashSubmitHandler)
	mux.HandleFunc("/api/approve", dashApproveHandler)
	mux.HandleFunc("/api/cancel", dashCancelHandler)
	mux.HandleFunc("/api/control", dashControlHandler)
	mux.HandleFunc("/api/sessions", dashSessionsHandler)
	mux.HandleFunc("/api/session", dashSessionHandler)
	return mux
}

func withDashboardAuth(t *testing.T, token string, allowWrite bool) {
	t.Helper()
	oldToken, oldWrite := dashToken, dashAllowWrite
	oldKey := dashCSRFKey
	dashToken, dashAllowWrite = token, allowWrite
	if err := initDashCSRFKey(); err != nil {
		t.Fatalf("init CSRF key: %v", err)
	}
	t.Cleanup(func() {
		dashToken, dashAllowWrite = oldToken, oldWrite
		dashCSRFKey = oldKey
	})
}

func mutationRequest(t *testing.T, target, token string, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7777")
	req.Header.Set("X-CSRF-Token", generateCSRF())
	if token != "" {
		req.Header.Set("X-Dash-Token", token)
	}
	return req
}

func readRequest(t *testing.T, target, token string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:7777"
	if token != "" {
		req.Header.Set("X-Dash-Token", token)
	}
	return req
}

func TestIsLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:7777": true,
		"[::1]:7777":     true,
		"localhost:7777": true,
		"0.0.0.0:7777":   false,
		"::7777":         false,
		"192.168.1.5:80": false,
		"127.0.0.1":      true,
	}
	for addr, want := range cases {
		if got := isLoopback(addr); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestDashboardLoopbackReadRequiresToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/", "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("loopback page without token = %d, want 200 token prompt; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Dashboard requires authentication") {
		t.Fatal("unauthenticated page must show the token prompt")
	}
}

func TestDashboardLoopbackReadAcceptsToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/", "secret-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("loopback read with token = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `name="dash-token" content="secret-token"`) {
		t.Fatal("page must receive the per-session token for mutations")
	}
	if !strings.Contains(w.Body.String(), `src="/dashboard.js?token=secret-token"`) {
		t.Fatal("page must load the authenticated same-origin script")
	}
}

func TestDashboardAPIReadRequiresToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/api/state", "")
	req.RemoteAddr = "192.168.1.20:12345"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("API read without token = %d, want 401", w.Code)
	}
}

func TestDashboardAssetAcceptsToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/dashboard.js", "secret-token")
	req.RemoteAddr = "192.168.1.20:12345"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("token-authenticated asset = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "function renderMarkdown") {
		t.Fatal("asset must contain the dashboard renderer")
	}
}

func TestDashboardLoopbackMutationRequiresToken(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "", `{"text":"hi"}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("loopback mutation without token = %d, want 401; body=%s", w.Code, w.Body.String())
	}
}

func TestDashboardMutationRequiresCSRF(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "secret-token", `{"text":"hi"}`)
	req.Header.Del("X-CSRF-Token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF = %d, want 403", w.Code)
	}
}

func TestDashboardMutationRejectsInvalidCSRF(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "secret-token", `{"text":"hi"}`)
	req.Header.Set("X-CSRF-Token", "wrong")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("invalid CSRF = %d, want 403", w.Code)
	}
}

func TestDashboardMutationRejectsCrossOrigin(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "secret-token", `{"text":"hi"}`)
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin mutation = %d, want 403", w.Code)
	}
}

func TestDashboardMutationRejectsForgedOrigin(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "secret-token", `{"text":"hi"}`)
	req.Header.Set("Origin", "http://127.0.0.1:7777.evil.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("forged origin = %d, want 403", w.Code)
	}
}

func TestDashboardRejectsRebindingHost(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/api/state", "secret-token")
	req.Host = "attacker.example"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("rebinding Host = %d, want 403", w.Code)
	}
}

func TestDashboardRejectsEmptyHost(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/api/state", "secret-token")
	req.Host = ""
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("empty Host = %d, want 403", w.Code)
	}
}

func TestDashboardAcceptsLocalhostAndIPHosts(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	for _, host := range []string{"localhost:7777", "127.0.0.1:7777", "[::1]:7777", "192.168.1.5:7777"} {
		req := readRequest(t, "/api/state", "secret-token")
		req.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("Host %q = %d, want 200", host, w.Code)
		}
	}
}

func TestDashboardMutationRejectsNonJSON(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := mutationRequest(t, "/api/submit", "secret-token", `text=hi`)
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON mutation = %d, want 415", w.Code)
	}
}

func TestDashboardMutationRejectsWrongMethod(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/api/submit", "secret-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET mutation path = %d, want 405", w.Code)
	}
	if got := w.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("Allow = %q, want POST", got)
	}
}

func TestDashboardValidMutationSucceeds(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	for len(core.BrowserSubmissions) > 0 {
		<-core.BrowserSubmissions
	}
	req := mutationRequest(t, "/api/submit", "secret-token", `{"text":"hello dashboard"}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("valid mutation = %d, want 202; body=%s", w.Code, w.Body.String())
	}
	if got := core.DrainBrowserSubmission(); got != "hello dashboard" {
		t.Fatalf("queued submission = %q", got)
	}
}

func TestDashboardMutationBodyIsBounded(t *testing.T) {
	withDashboardAuth(t, "secret-token", true)
	h := dashboardHandler(testDashboardMux())
	large := `{"text":"` + strings.Repeat("x", maxMutationBody) + `"}`
	req := mutationRequest(t, "/api/submit", "secret-token", large)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized mutation = %d, want 400", w.Code)
	}
}

func TestDashboardCSPForbidsInlineScript(t *testing.T) {
	withDashboardAuth(t, "secret-token", false)
	h := dashboardHandler(testDashboardMux())
	req := readRequest(t, "/", "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'unsafe-inline'") {
		t.Fatalf("CSP must permit only same-origin script: %q", csp)
	}
	if strings.Contains(dashJS, "innerHTML") {
		t.Fatal("dashboard.js must not use innerHTML with model or transcript data")
	}
}

func TestDashboardAccessibleControls(t *testing.T) {
	for _, want := range []string{
		`role="status" aria-live="polite"`,
		`id="prompt"`,
		`aria-label="Prompt for the agent"`,
		`aria-label="Send prompt"`,
		`id="session-feed"`,
		`name="dash-control-token"`,
		`<textarea id="prompt"`,
		`src="/render.js`,
		`src="/dashboard.js`,
	} {
		if !strings.Contains(dashHTML, want) {
			t.Fatalf("dashboard markup missing accessibility attribute %q", want)
		}
	}
	assets := dashJS + "\n" + dashJSEntry
	for _, want := range []string{
		`box.setAttribute('role', 'group')`,
		`'Approval required for '`,
		`question.setAttribute('role', 'status')`,
		`yes.setAttribute('aria-label', 'Approve once')`,
		`always.setAttribute('aria-label', 'Always approve ' + String(ev.tool || 'tool'));`,
		`no.setAttribute('aria-label', 'Deny approval')`,
	} {
		if !strings.Contains(assets, want) {
			t.Fatalf("dashboard script missing accessibility behavior %q", want)
		}
	}
}

func TestDashboardJSAsset(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/dashboard.js", nil)
	w := httptest.NewRecorder()
	dashJSHandler(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("asset = %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if !strings.Contains(w.Body.String(), "function renderMarkdown") {
		t.Fatal("asset must contain dashboard renderer")
	}
}
