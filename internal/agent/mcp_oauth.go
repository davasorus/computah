// OAuth 2.1 authorization-code support for HTTP MCP servers. Interactive
// login is a separate command: normal agent startup reads saved credentials
// and reports when `computah mcp login <name>` is required instead of opening
// browser windows in the background.
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

const (
	mcpOAuthTimeout      = 5 * time.Minute
	mcpOAuthCallbackPath = "/oauth/callback"
)

var (
	// errMCPOAuthLoginRequired lets the supervisor pause instead of retrying
	// the same unauthorized request until the user runs the login command.
	errMCPOAuthLoginRequired = errors.New("MCP OAuth sign-in required")
	// errMCPOAuthChanged distinguishes a server URL change from a transient
	// connection failure.
	errMCPOAuthChanged = errors.New("MCP OAuth server configuration changed")
)

// MCPLoginOptions controls the interactive command's terminal and browser.
type MCPLoginOptions struct {
	In         io.Reader
	Out        io.Writer
	OpenURL    func(string) error
	HTTPClient *http.Client
	Timeout    time.Duration
	// Version is used in the MCP client identity during the verification
	// connection. Empty means "devel".
	Version string
}

// MCPLogin performs the interactive authorization-code flow and verifies the
// result with a real MCP connection and tools/list before it reports success.
func MCPLogin(name string, serverCfg MCPServerConfig, opts MCPLoginOptions) error {
	if serverCfg.URL == "" {
		return errors.New("server has no url; OAuth applies only to HTTP MCP servers")
	}
	if serverCfg.EffectiveAuthMode() != "oauth" {
		return errors.New("server does not use OAuth; configure auth as oauth to sign in")
	}
	if opts.Out == nil {
		return errors.New("login output writer is required")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = mcpOAuthTimeout
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = mcpOAuthHTTPClient(serverCfg)
	}
	if opts.OpenURL == nil {
		opts.OpenURL = openBrowserURL
	}
	if opts.Version == "" {
		opts.Version = "devel"
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("start OAuth callback listener: %w", err)
	}
	redirectURL := "http://" + listener.Addr().String() + mcpOAuthCallbackPath
	callback := newOAuthCallback(listener)
	defer callback.Close()
	var pendingCred *mcpOAuthCredential

	// NewAuthorizationCodeHandler calls the fetcher only after discovery and
	// dynamic client registration. The resolved client and token endpoint are
	// saved in NewTokenSource, after the authorization-code exchange.
	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		RedirectURL: redirectURL,
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{
				ClientName:              "computah",
				RedirectURIs:            []string{redirectURL},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
			},
		},
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			return callback.fetch(ctx, args.URL, opts)
		},
		RequestRefreshToken: true,
		// RFC 9207 support is optional. A matching issuer is accepted when
		// a provider sends it without advertising support; a mismatch is
		// still rejected by the SDK.
		AcceptUnadvertisedIss: true,
		Client:                opts.HTTPClient,
		NewTokenSource: func(ctx context.Context, oauthCfg *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			cred := credentialFromOAuthConfig(oauthCfg, tok, canonicalMCPOAuthURL(serverCfg.URL))
			pendingCred = cred
			base := oauthCfg.TokenSource(ctx, cloneOAuthToken(tok))
			session := newMCPOAuthSession(name, cred, base, opts.HTTPClient)
			session.requireSaved = false
			return session, nil
		},
	})
	if err != nil {
		return err
	}

	transport := &mcp.StreamableClientTransport{
		Endpoint:             canonicalMCPOAuthURL(serverCfg.URL),
		HTTPClient:           opts.HTTPClient,
		DisableStandaloneSSE: true,
		MaxRetries:           mcpStreamMaxRetries,
		OAuthHandler:         handler,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "computah", Version: opts.Version}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("tools/list: %w", err)
	}
	if pendingCred == nil {
		return errors.New("OAuth completed without a token")
	}
	if err := saveMCPOAuthCredential(name, pendingCred); err != nil {
		return fmt.Errorf("save OAuth credential: %w", err)
	}
	_, _ = fmt.Fprintf(opts.Out, "mcp: %s OAuth sign-in complete — %d tool(s) available\n", name, len(tools.Tools))
	return nil
}

func canonicalMCPOAuthURL(raw string) string {
	return strings.TrimRight(raw, "/")
}

func mcpOAuthHTTPClient(cfg MCPServerConfig) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.Insecure {
		base.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &http.Client{Timeout: mcpCallTimeout + 30*time.Second, Transport: base}
}

func credentialFromOAuthConfig(cfg *oauth2.Config, tok *oauth2.Token, serverURL string) *mcpOAuthCredential {
	return &mcpOAuthCredential{
		ServerURL:    serverURL,
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		TokenURL:     cfg.Endpoint.TokenURL,
		AuthStyle:    int(cfg.Endpoint.AuthStyle),
		Token:        cloneOAuthToken(tok),
	}
}

// oauthHandlerForServer gives a URL server without a static token a runtime
// OAuth handler. The handler starts with no credentials, so public servers
// work anonymously. If the server answers 401, Authorize asks the user to
// run `computah mcp login <name>` instead of opening a background browser.
func oauthHandlerForServer(name string, cfg MCPServerConfig) (auth.OAuthHandler, error) {
	if cfg.URL == "" || cfg.EffectiveAuthMode() != "oauth" {
		return nil, nil
	}
	cred, err := loadMCPOAuthCredential(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errMCPOAuthLoginRequired, err)
	}
	if cred != nil && cred.ServerURL != canonicalMCPOAuthURL(cfg.URL) {
		return nil, fmt.Errorf("%w; run `computah mcp login %s` for the new URL", errMCPOAuthChanged, name)
	}
	return &runtimeOAuthHandler{
		name:       name,
		serverURL:  canonicalMCPOAuthURL(cfg.URL),
		httpClient: mcpOAuthHTTPClient(cfg),
	}, nil
}

func newRuntimeOAuthHandler(name string, cfg MCPServerConfig) auth.OAuthHandler {
	return &runtimeOAuthHandler{
		name:       name,
		serverURL:  canonicalMCPOAuthURL(cfg.URL),
		httpClient: mcpOAuthHTTPClient(cfg),
	}
}

func isMCPOAuthActionRequired(err error) bool {
	if errors.Is(err, errMCPOAuthLoginRequired) || errors.Is(err, errMCPOAuthChanged) {
		return true
	}
	// A revoked or expired refresh token cannot be fixed by retries. Ask for
	// a fresh browser login instead of exhausting the reconnect budget.
	var retrieveErr *oauth2.RetrieveError
	return errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant"
}

// runtimeOAuthHandler refreshes saved tokens but never opens a browser. A 401
// at runtime means the saved session is no longer valid, so it asks for login.
type runtimeOAuthHandler struct {
	name       string
	serverURL  string
	httpClient *http.Client
	mu         sync.Mutex
	src        oauth2.TokenSource
}

func (h *runtimeOAuthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cred, err := loadMCPOAuthCredential(h.name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errMCPOAuthLoginRequired, err)
	}
	if cred == nil {
		// No credentials yet: let the transport try anonymously. Public
		// servers will succeed, and private servers will return 401 and invoke
		// Authorize, which asks the user to run the login command. Drop any
		// stale in-memory source left by a removed credential file.
		h.src = nil
		return nil, nil
	}
	if h.src != nil {
		return h.src, nil
	}
	if cred.Token == nil || cred.Token.AccessToken == "" {
		return nil, fmt.Errorf("%w; run `computah mcp login %s`", errMCPOAuthLoginRequired, h.name)
	}
	if cred.ServerURL != h.serverURL {
		return nil, fmt.Errorf("%w; run `computah mcp login %s` for the configured URL", errMCPOAuthChanged, h.name)
	}
	cfg, tok, err := persistedOAuthConfig(cred)
	if err != nil {
		return nil, err
	}
	refreshCtx := context.WithValue(context.Background(), oauth2.HTTPClient, h.httpClient)
	h.src = newMCPOAuthSession(h.name, cred, cfg.TokenSource(refreshCtx, tok), h.httpClient)
	return h.src, nil
}

func (h *runtimeOAuthHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
	}
	return fmt.Errorf("%w; run `computah mcp login %s`", errMCPOAuthLoginRequired, h.name)
}

// mcpOAuthSession persists each token change produced by the OAuth token
// source. It serializes calls within this process and takes a short
// cross-process lock while refreshing, so two computah processes cannot use
// the same rotating refresh token at the same time.
type mcpOAuthSession struct {
	name         string
	httpClient   *http.Client
	mu           sync.Mutex
	cred         *mcpOAuthCredential
	src          oauth2.TokenSource
	requireSaved bool
}

func newMCPOAuthSession(name string, cred *mcpOAuthCredential, src oauth2.TokenSource, httpClient *http.Client) *mcpOAuthSession {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &mcpOAuthSession{name: name, cred: cred, src: src, httpClient: httpClient, requireSaved: true}
}

func (s *mcpOAuthSession) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockMCPOAuthToken(s.name)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Another process may have refreshed and rotated the token while this
	// process waited for the lock. Reload before using our in-memory copy.
	fresh, loadErr := loadMCPOAuthCredential(s.name)
	if loadErr != nil {
		return nil, fmt.Errorf("%w: %v", errMCPOAuthLoginRequired, loadErr)
	}
	if fresh == nil {
		if s.requireSaved || s.cred == nil {
			return nil, fmt.Errorf("%w; run `computah mcp login %s`", errMCPOAuthLoginRequired, s.name)
		}
		// Interactive login verifies with tools/list before it saves the
		// credential. Use the in-memory credential for that verification.
		if err := s.rebuildTokenSource(); err != nil {
			return nil, err
		}
	} else {
		if fresh.ServerURL != s.cred.ServerURL {
			return nil, fmt.Errorf("%w; run `computah mcp login %s` for the configured URL", errMCPOAuthChanged, s.name)
		}
		s.cred = fresh
		if err := s.rebuildTokenSource(); err != nil {
			return nil, err
		}
	}
	tok, err := s.src.Token()
	if err != nil {
		return nil, err
	}
	if s.cred != nil && (s.cred.Token == nil ||
		s.cred.Token.AccessToken != tok.AccessToken ||
		s.cred.Token.RefreshToken != tok.RefreshToken ||
		!s.cred.Token.Expiry.Equal(tok.Expiry)) {
		s.cred.Token = cloneOAuthToken(tok)
		if err := saveMCPOAuthCredential(s.name, s.cred); err != nil {
			return nil, fmt.Errorf("save refreshed OAuth token: %w", err)
		}
	}
	return tok, nil
}

func (s *mcpOAuthSession) rebuildTokenSource() error {
	cfg, tok, err := persistedOAuthConfig(s.cred)
	if err != nil {
		return err
	}
	refreshCtx := context.WithValue(context.Background(), oauth2.HTTPClient, s.httpClient)
	s.src = cfg.TokenSource(refreshCtx, tok)
	return nil
}

func lockMCPOAuthToken(name string) (func(), error) {
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock := flock.New(path + ".lock")
	ctx, cancel := context.WithTimeout(context.Background(), mcpCallTimeout)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("lock OAuth credential: %w", err)
	}
	if !ok {
		return nil, errors.New("timed out waiting for OAuth credential lock")
	}
	return func() { _ = lock.Unlock() }, nil
}

func cloneOAuthToken(tok *oauth2.Token) *oauth2.Token {
	if tok == nil {
		return nil
	}
	cp := *tok
	return &cp
}

func persistedOAuthConfig(cred *mcpOAuthCredential) (*oauth2.Config, *oauth2.Token, error) {
	if cred == nil || cred.Token == nil {
		return nil, nil, errors.New("missing OAuth credential")
	}
	cfg := &oauth2.Config{
		ClientID:     cred.ClientID,
		ClientSecret: cred.ClientSecret,
		Endpoint: oauth2.Endpoint{
			TokenURL:  cred.TokenURL,
			AuthStyle: oauth2.AuthStyle(cred.AuthStyle),
		},
	}
	return cfg, cloneOAuthToken(cred.Token), nil
}

// oauthCallback receives one loopback redirect. The listener and redirect URI
// are fixed before dynamic client registration so the same URI is registered,
// authorized, and exchanged.
type oauthCallback struct {
	server    *http.Server
	result    chan callbackResult
	closeOnce sync.Once
}

type callbackResult struct {
	result *auth.AuthorizationResult
	err    error
}

func newOAuthCallback(listener net.Listener) *oauthCallback {
	c := &oauthCallback{result: make(chan callbackResult, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc(mcpOAuthCallbackPath, c.serveHTTP)
	c.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := c.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.send(callbackResult{err: err})
		}
	}()
	return c
}

func (c *oauthCallback) serveHTTP(w http.ResponseWriter, r *http.Request) {
	res, err := callbackResultFromQuery(r.URL.Query())
	if err != nil {
		http.Error(w, "computah: sign-in did not complete. You can close this window.", http.StatusBadRequest)
		c.send(callbackResult{err: err})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "computah: sign-in complete. You can close this window.")
	c.send(callbackResult{result: res})
}

func callbackResultFromQuery(q url.Values) (*auth.AuthorizationResult, error) {
	if errCode := q.Get("error"); errCode != "" {
		desc := q.Get("error_description")
		if desc == "" {
			desc = errCode
		}
		return nil, fmt.Errorf("OAuth authorization failed: %s", desc)
	}
	res := &auth.AuthorizationResult{
		Code:  q.Get("code"),
		State: q.Get("state"),
		Iss:   q.Get("iss"),
	}
	if res.Code == "" || res.State == "" {
		return nil, errors.New("OAuth callback missing code or state")
	}
	return res, nil
}

func (c *oauthCallback) send(res callbackResult) {
	select {
	case c.result <- res:
	default:
	}
}

func (c *oauthCallback) fetch(ctx context.Context, authURL string, opts MCPLoginOptions) (*auth.AuthorizationResult, error) {
	_, _ = fmt.Fprintln(opts.Out, "Open this URL to authorize computah:")
	_, _ = fmt.Fprintln(opts.Out, authURL)
	_, _ = fmt.Fprintln(opts.Out, "Waiting for the browser callback. If the callback cannot connect, paste the full redirected URL here.")
	if err := opts.OpenURL(authURL); err != nil {
		_, _ = fmt.Fprintf(opts.Out, "Could not open a browser automatically: %v\n", err)
	}

	paste := make(chan callbackResult, 1)
	go readPastedRedirect(opts.In, paste)
	select {
	case res := <-c.result:
		return res.result, res.err
	case res := <-paste:
		return res.result, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readPastedRedirect handles headless or WSL sessions where the browser
// callback may be unable to reach this loopback listener.
func readPastedRedirect(in io.Reader, out chan<- callbackResult) {
	if in == nil {
		return
	}
	buf := make([]byte, 64<<10)
	n, _ := in.Read(buf)
	line := strings.TrimSpace(string(buf[:n]))
	if line == "" {
		return
	}
	u, err := url.Parse(line)
	if err != nil {
		out <- callbackResult{err: fmt.Errorf("parse pasted callback URL: %w", err)}
		return
	}
	res, err := callbackResultFromQuery(u.Query())
	out <- callbackResult{result: res, err: err}
}

func (c *oauthCallback) Close() {
	c.closeOnce.Do(func() {
		_ = c.server.Close()
	})
}

func openBrowserURL(raw string) error {
	var cmd *exec.Cmd
	switch {
	case runtime.GOOS == "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw)
	case runtime.GOOS == "darwin":
		cmd = exec.Command("open", raw)
	case isWSL():
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", raw)
	default:
		cmd = exec.Command("xdg-open", raw)
	}
	return cmd.Start()
}
