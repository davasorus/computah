package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// fakeOAuthProvider is a small OAuth 2.1 authorization server for tests. It
// supports discovery, dynamic registration, authorization-code + PKCE, and
// refresh-token rotation.
type fakeOAuthProvider struct {
	t *testing.T

	mux *http.ServeMux
	srv *httptest.Server

	mu            sync.Mutex
	clients       map[string]registeredOAuthClient
	codes         map[string]authCodeGrant
	accessTokens  map[string]bool
	refreshTokens map[string]bool
	refreshCount  atomic.Int32
	lastChallenge string
}

type registeredOAuthClient struct {
	RedirectURIs []string
}

type authCodeGrant struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
}

func newFakeOAuthProvider(t *testing.T) *fakeOAuthProvider {
	t.Helper()
	p := &fakeOAuthProvider{
		t:             t,
		mux:           http.NewServeMux(),
		clients:       map[string]registeredOAuthClient{},
		codes:         map[string]authCodeGrant{},
		accessTokens:  map[string]bool{},
		refreshTokens: map[string]bool{},
	}
	p.mux.HandleFunc("/oauth-authorization-server", p.handleMetadata)
	p.mux.HandleFunc("/register", p.handleRegister)
	p.mux.HandleFunc("/authorize", p.handleAuthorize)
	p.mux.HandleFunc("/token", p.handleToken)
	p.srv = httptest.NewServer(p.mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeOAuthProvider) issuer() string { return p.srv.URL }

func (p *fakeOAuthProvider) handleMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
		Issuer:                            p.issuer(),
		AuthorizationEndpoint:             p.issuer() + "/authorize",
		TokenEndpoint:                     p.issuer() + "/token",
		JWKSURI:                           p.issuer() + "/jwks",
		RegistrationEndpoint:              p.issuer() + "/register",
		ScopesSupported:                   []string{"offline_access"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		AuthorizationResponseIssParameterSupported: true,
	})
}

func (p *fakeOAuthProvider) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var meta oauthex.ClientRegistrationMetadata
	if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	clientID := "client-" + fmt.Sprint(len(p.clients)+1)
	p.mu.Lock()
	p.clients[clientID] = registeredOAuthClient{RedirectURIs: append([]string(nil), meta.RedirectURIs...)}
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"client_id":                  clientID,
		"redirect_uris":              meta.RedirectURIs,
		"grant_types":                meta.GrantTypes,
		"response_types":             meta.ResponseTypes,
		"token_endpoint_auth_method": "none",
		"client_id_issued_at":        0,
	})
}

func (p *fakeOAuthProvider) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	if q.Get("code_challenge_method") != "S256" {
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	client, ok := p.clients[clientID]
	p.mu.Unlock()
	if !ok || !containsString(client.RedirectURIs, redirectURI) {
		http.Error(w, "unknown client or redirect", http.StatusBadRequest)
		return
	}
	code := "code-" + fmt.Sprint(time.Now().UnixNano())
	p.mu.Lock()
	p.codes[code] = authCodeGrant{
		ClientID:      clientID,
		RedirectURI:   redirectURI,
		CodeChallenge: q.Get("code_challenge"),
	}
	p.mu.Unlock()
	u, _ := url.Parse(redirectURI)
	out := u.Query()
	out.Set("code", code)
	out.Set("state", q.Get("state"))
	out.Set("iss", p.issuer())
	u.RawQuery = out.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (p *fakeOAuthProvider) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		code := r.Form.Get("code")
		p.mu.Lock()
		grant, ok := p.codes[code]
		delete(p.codes, code)
		p.mu.Unlock()
		if !ok {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		if r.Form.Get("client_id") != grant.ClientID || r.Form.Get("redirect_uri") != grant.RedirectURI {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if verifier == "" || challenge != grant.CodeChallenge {
			http.Error(w, `{"error":"invalid_grant","error_description":"bad PKCE verifier"}`, http.StatusBadRequest)
			return
		}
		p.lastChallenge = challenge
		p.writeToken(w, "access-"+code, "refresh-"+code)
	case "refresh_token":
		old := r.Form.Get("refresh_token")
		p.mu.Lock()
		valid := p.refreshTokens[old]
		delete(p.refreshTokens, old)
		p.mu.Unlock()
		if !valid {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		p.refreshCount.Add(1)
		newAccess := fmt.Sprintf("access-refreshed-%d", p.refreshCount.Load())
		newRefresh := fmt.Sprintf("refresh-rotated-%d", p.refreshCount.Load())
		p.writeToken(w, newAccess, newRefresh)
	default:
		http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
	}
}

func (p *fakeOAuthProvider) writeToken(w http.ResponseWriter, access, refresh string) {
	p.mu.Lock()
	p.accessTokens[access] = true
	p.refreshTokens[refresh] = true
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"refresh_token": refresh,
		"expires_in":    3600,
	})
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestMCPOAuthLoginAndReconnect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	provider := newFakeOAuthProvider(t)

	protected := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return buildTestMCPServer() }, nil)
	var resource *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
			Resource:             resource.URL + "/mcp",
			AuthorizationServers: []string{provider.issuer()},
			ScopesSupported:      []string{"offline_access"},
		})
	})
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		provider.mu.Lock()
		valid := provider.accessTokens[token]
		provider.mu.Unlock()
		if !valid {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+resource.URL+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		protected.ServeHTTP(w, r)
	}))
	resource = httptest.NewServer(mux)
	t.Cleanup(resource.Close)

	var out bytes.Buffer
	opened := make(chan string, 1)
	client := resource.Client()
	err := MCPLogin("test", MCPServerConfig{URL: resource.URL + "/mcp"}, MCPLoginOptions{
		In:         strings.NewReader(""),
		Out:        &out,
		HTTPClient: client,
		Timeout:    10 * time.Second,
		OpenURL: func(authURL string) error {
			opened <- authURL
			// Complete the browser leg: fetch the authorization redirect,
			// then call the loopback callback as the browser would.
			noRedirect := &http.Client{
				Transport: client.Transport,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
			resp, err := noRedirect.Get(authURL)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			loc, err := resp.Location()
			if err != nil {
				return err
			}
			go func() {
				resp, err := client.Get(loc.String())
				if err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("MCPLogin: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "OAuth sign-in complete") {
		t.Fatalf("login output = %q", out.String())
	}
	select {
	case authURL := <-opened:
		u, _ := url.Parse(authURL)
		if u.Query().Get("code_challenge_method") != "S256" {
			t.Fatalf("authorization URL missing PKCE: %s", authURL)
		}
	default:
		t.Fatal("browser was not opened")
	}

	cred, err := loadMCPOAuthCredential("test")
	if err != nil || cred == nil {
		t.Fatalf("load credential: %#v, %v", cred, err)
	}
	if cred.ServerURL != resource.URL+"/mcp" {
		t.Fatalf("credential URL = %q", cred.ServerURL)
	}
	if cred.Token.AccessToken == "" || cred.Token.RefreshToken == "" {
		t.Fatalf("incomplete token: %#v", cred.Token)
	}
	info, err := os.Stat(filepath.Join(home, ".agent", "mcp-oauth", filepath.Base(credentialPathForTest(t, "test"))))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("credential mode = %o", info.Mode().Perm())
		}
	}

	// A fresh runtime handler must use the saved token without opening a
	// browser and must reconnect through the normal MCP supervisor path.
	srv := newMCPServer("test", MCPServerConfig{URL: resource.URL + "/mcp", NoPrefix: true, AutoApprove: true})
	count, err := srv.connect()
	if err != nil {
		t.Fatalf("saved-token connect: %v", err)
	}
	defer srv.stop()
	if count != 2 {
		t.Fatalf("tool count = %d", count)
	}
	if out := srv.callTool("vault_patch", map[string]any{"path": "saved.md"}); !strings.Contains(out, "did vault_patch saved.md") {
		t.Fatalf("saved-token tool call = %q", out)
	}
}

func credentialPathForTest(t *testing.T, name string) string {
	t.Helper()
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMCPOAuthRefreshPersistsRotatedToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	provider := newFakeOAuthProvider(t)

	cred := &mcpOAuthCredential{
		ServerURL: "https://example.test/mcp",
		ClientID:  "client-1",
		TokenURL:  provider.issuer() + "/token",
		Token: &oauth2.Token{
			AccessToken:  "expired",
			RefreshToken: "refresh-seed",
			Expiry:       time.Now().Add(-time.Hour),
		},
	}
	provider.mu.Lock()
	provider.refreshTokens["refresh-seed"] = true
	provider.mu.Unlock()
	if err := saveMCPOAuthCredential("refresh", cred); err != nil {
		t.Fatal(err)
	}

	handler := newRuntimeOAuthHandler("refresh", MCPServerConfig{URL: cred.ServerURL})
	handler.(*runtimeOAuthHandler).httpClient = provider.srv.Client()
	ts, err := handler.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ts.Token()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.AccessToken, "access-refreshed-") || !strings.HasPrefix(tok.RefreshToken, "refresh-rotated-") {
		t.Fatalf("refreshed token = %#v", tok)
	}
	saved, err := loadMCPOAuthCredential("refresh")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Token.AccessToken != tok.AccessToken || saved.Token.RefreshToken != tok.RefreshToken {
		t.Fatalf("saved token = %#v, want %#v", saved.Token, tok)
	}
}

func TestMCPOAuthInvalidGrantRequiresLogin(t *testing.T) {
	err := &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
	if !isMCPOAuthActionRequired(fmt.Errorf("refresh: %w", err)) {
		t.Fatal("invalid_grant must request a fresh login")
	}
	if isMCPOAuthActionRequired(&oauth2.RetrieveError{ErrorCode: "temporarily_unavailable"}) {
		t.Fatal("temporary OAuth errors must retain retry behavior")
	}
}

func TestMCPOAuthCallbackRejectsErrorAndMissingFields(t *testing.T) {
	if _, err := callbackResultFromQuery(url.Values{"error": {"access_denied"}, "error_description": {"user cancelled"}}); err == nil || !strings.Contains(err.Error(), "user cancelled") {
		t.Fatalf("error callback = %v", err)
	}
	if _, err := callbackResultFromQuery(url.Values{"code": {"only-code"}}); err == nil {
		t.Fatal("missing state must fail")
	}
	res, err := callbackResultFromQuery(url.Values{"code": {"c"}, "state": {"s"}, "iss": {"issuer"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != "c" || res.State != "s" || res.Iss != "issuer" {
		t.Fatalf("callback result = %#v", res)
	}
}

func TestMCPOAuthCallbackListenerReceivesCode(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	callback := newOAuthCallback(listener)
	defer callback.Close()
	go func() {
		resp, err := http.Get("http://" + listener.Addr().String() + mcpOAuthCallbackPath + "?code=c&state=s")
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case res := <-callback.result:
		if res.err != nil || res.result.Code != "c" || res.result.State != "s" {
			t.Fatalf("callback = %#v, %v", res.result, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("callback timed out")
	}
}

func TestMCPOAuthCredentialBoundToServerURL(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := saveMCPOAuthCredential("bound", &mcpOAuthCredential{
		ServerURL: "https://one.example/mcp",
		ClientID:  "client",
		TokenURL:  "https://one.example/token",
		Token:     &oauth2.Token{AccessToken: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := oauthHandlerForServer("bound", MCPServerConfig{URL: "https://two.example/mcp"}); !isMCPOAuthActionRequired(err) {
		t.Fatalf("different URL must require a fresh login, got %v", err)
	}
	if h, err := oauthHandlerForServer("bound", MCPServerConfig{URL: "https://one.example/mcp/"}); err != nil || h == nil {
		t.Fatalf("same URL with trailing slash must load credentials: %v", err)
	}
}

func TestMCPOAuth401DoesNotStartBrowser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://example.test/metadata"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	opts := MCPLoginOptions{
		In:      strings.NewReader(""),
		Out:     &bytes.Buffer{},
		OpenURL: func(string) error { called = true; return nil },
		Timeout: 100 * time.Millisecond,
	}
	err := MCPLogin("private", MCPServerConfig{URL: server.URL}, opts)
	if err == nil {
		t.Fatal("private server login should fail without a valid OAuth provider")
	}
	// This test only asserts no browser is opened by the runtime reconnect
	// path; the interactive login path is covered by TestMCPOAuthLoginAndReconnect.
	srv := newMCPServer("private", MCPServerConfig{URL: server.URL})
	_, err = srv.connect()
	if !isMCPOAuthActionRequired(err) {
		t.Fatalf("runtime 401 should require login, got %v", err)
	}
	if called {
		t.Fatal("runtime path opened a browser")
	}
}

func TestMCPAuthStaticTokenUnaffectedByOAuth(t *testing.T) {
	// Existing TestMCPHTTPTransport covers the successful static-token path.
	h, err := oauthHandlerForServer("static", MCPServerConfig{URL: "https://example.test/mcp", Token: "tok"})
	if err != nil || h != nil {
		t.Fatalf("static token must bypass OAuth handler: %v, %#v", err, h)
	}
	h, err = oauthHandlerForServer("env", MCPServerConfig{URL: "https://example.test/mcp", TokenEnv: "TOKEN"})
	if err != nil || h != nil {
		t.Fatalf("token_env must bypass OAuth handler: %v, %#v", err, h)
	}
}

func TestMCPOAuthConcurrentRefreshUsesRotationOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	provider := newFakeOAuthProvider(t)
	provider.refreshTokens["refresh-seed"] = true

	cred := &mcpOAuthCredential{
		ServerURL: "https://example.test/mcp",
		ClientID:  "client-1",
		TokenURL:  provider.issuer() + "/token",
		Token: &oauth2.Token{
			AccessToken:  "expired",
			RefreshToken: "refresh-seed",
			Expiry:       time.Now().Add(-time.Hour),
		},
	}
	if err := saveMCPOAuthCredential("concurrent", cred); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			handler := newRuntimeOAuthHandler("concurrent", MCPServerConfig{URL: cred.ServerURL})
			handler.(*runtimeOAuthHandler).httpClient = provider.srv.Client()
			ts, err := handler.TokenSource(context.Background())
			if err != nil {
				errs <- err
				return
			}
			tok, err := ts.Token()
			if err != nil {
				errs <- err
				return
			}
			if tok.AccessToken == "" {
				errs <- errors.New("empty access token")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := provider.refreshCount.Load(); got != 1 {
		t.Fatalf("refresh count = %d, want 1", got)
	}
	saved, err := loadMCPOAuthCredential("concurrent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(saved.Token.RefreshToken, "refresh-rotated-") {
		t.Fatalf("saved refresh token = %q", saved.Token.RefreshToken)
	}
}

func TestMCPOAuthRuntimeHandlerPicksUpNewCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	handler := newRuntimeOAuthHandler("late", MCPServerConfig{URL: "https://example.test/mcp"})
	ts, err := handler.TokenSource(context.Background())
	if err != nil || ts != nil {
		t.Fatalf("before login: token source = %#v, err = %v", ts, err)
	}
	if err := saveMCPOAuthCredential("late", &mcpOAuthCredential{
		ServerURL: "https://example.test/mcp",
		ClientID:  "client",
		TokenURL:  "https://example.test/token",
		Token:     &oauth2.Token{AccessToken: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	ts, err = handler.TokenSource(context.Background())
	if err != nil || ts == nil {
		t.Fatalf("after login: token source = %#v, err = %v", ts, err)
	}
}

func TestMCPOAuthStatusNeverExposesTokens(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := MCPServerConfig{URL: "https://example.test/mcp"}
	status := MCPOAuthStatusFor("status", cfg)
	if !status.NeedsLogin {
		t.Fatalf("missing credential status = %#v", status)
	}
	if err := saveMCPOAuthCredential("status", &mcpOAuthCredential{
		ServerURL: cfg.URL,
		ClientID:  "client",
		TokenURL:  "https://example.test/token",
		Token: &oauth2.Token{
			AccessToken:  "secret-access",
			RefreshToken: "secret-refresh",
			Expiry:       time.Now().Add(time.Hour),
		},
	}); err != nil {
		t.Fatal(err)
	}
	status = MCPOAuthStatusFor("status", cfg)
	if !status.HasCredentials || status.NeedsLogin || !status.Refreshable {
		t.Fatalf("saved credential status = %#v", status)
	}
	text := fmt.Sprintf("%#v", status)
	if strings.Contains(text, "secret-access") || strings.Contains(text, "secret-refresh") {
		t.Fatalf("status exposes token material: %s", text)
	}
}

func TestMCPOAuthLogoutRemovesCredential(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := saveMCPOAuthCredential("logout", &mcpOAuthCredential{
		ServerURL: "https://example.test/mcp",
		ClientID:  "client",
		TokenURL:  "https://example.test/token",
		Token:     &oauth2.Token{AccessToken: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveMCPOAuthCredentials("logout")
	if err != nil || !removed {
		t.Fatalf("remove: removed=%v err=%v", removed, err)
	}
	cred, err := loadMCPOAuthCredential("logout")
	if err != nil || cred != nil {
		t.Fatalf("credential survived logout: %#v, %v", cred, err)
	}
}

func TestRedactedConfigKeepsMCPServers(t *testing.T) {
	cfg := Config{MCPServers: map[string]MCPServerConfig{
		"remote": {URL: "https://example.test/mcp", Token: "secret", TokenEnv: "TOKEN", Headers: map[string]string{"X-API-Key": "secret-key"}},
	}}
	got := RedactedConfig(cfg)
	server, ok := got.MCPServers["remote"]
	if !ok {
		t.Fatal("redacted config dropped MCP servers")
	}
	if server.URL != "https://example.test/mcp" || server.Token != "[redacted]" || server.TokenEnv != "[redacted]" {
		t.Fatalf("redacted server = %#v", server)
	}
	if server.Headers["X-API-Key"] != "[redacted]" {
		t.Fatalf("redacted headers = %#v", server.Headers)
	}
}

func TestMCPAuthModes(t *testing.T) {
	cases := []struct {
		name string
		cfg  MCPServerConfig
		want string
	}{
		{"legacy token", MCPServerConfig{Token: "t"}, "api_key"},
		{"legacy token env", MCPServerConfig{TokenEnv: "TOKEN"}, "api_key"},
		{"legacy no token", MCPServerConfig{URL: "https://example.test/mcp"}, "oauth"},
		{"explicit api key", MCPServerConfig{Auth: "api_key", Token: "t"}, "api_key"},
		{"explicit oauth", MCPServerConfig{Auth: "oauth"}, "oauth"},
		{"explicit none", MCPServerConfig{Auth: "none"}, "none"},
		{"case and space", MCPServerConfig{Auth: " NONE "}, "none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveAuthMode(); got != tc.want {
				t.Fatalf("EffectiveAuthMode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMCPNoAuthDoesNotSendCredentials(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	srv := newMCPServer("anon", MCPServerConfig{
		URL:      server.URL,
		Auth:     "none",
		Token:    "must-not-be-sent",
		TokenEnv: "MUST_NOT_BE_SENT",
		Headers: map[string]string{
			"Authorization": "Bearer must-not-be-sent",
			"X-API-Key":     "must-not-be-sent",
			"X-Trace":       "keep-me",
		},
	})
	transport, _, err := srv.mcpTransport(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	httpTransport := transport.(*mcp.StreamableClientTransport)
	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	resp, err := httpTransport.HTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("Authorization") != "" || got.Get("X-API-Key") != "" {
		t.Fatalf("auth none sent credentials: %v", got)
	}
	if got.Get("X-Trace") != "keep-me" {
		t.Fatalf("auth none dropped non-credential headers: %v", got)
	}
}
