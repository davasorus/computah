// MCP (Model Context Protocol) client — built on the official Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp).
//
// This used to be a hand-rolled JSON-RPC client. It now delegates to the
// canonical SDK, which tracks the spec (protocol version negotiation, both
// transports, session management, notifications, cancellation) so we don't
// chase it by hand. The config surface and registry behavior are unchanged:
// each configured server's tools/list result is registered alongside the
// built-ins, calls proxy through as tools/call, and the model can't tell an
// MCP tool from a native one.
//
// Config (~/.agent/config.json):
//
//	"mcp_servers": {
//	  "pg":    {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-postgres", "postgres://..."]},
//	  "engram": {"url": "http://localhost:8088/mcp/", "no_prefix": true, "prefer": true},
//	  "sbx":   {"command": "sandbox", "args": ["mcp", "-image", "python:3-alpine"], "prefer": true,
//	           "prefer_hint": "a locked-down, network-less sandbox. Run untrusted or unfamiliar code here (sbx_run_script / sbx_run_sandbox) before running it on the host."}
//	}
//
// Two transports: "command" (stdio child process) or "url" (Streamable
// HTTP). Tool names are prefixed with the server name (pg_query) unless
// "no_prefix" is set. "prefer" surfaces the server in the system prompt;
// "prefer_hint" overrides the default notes-server wording for non-notes
// servers (e.g. a sandbox).
//
// Each server has a supervisor. A successful initial connection registers
// tools synchronously, preserving startup order for command-tool shadow
// checks. After that, a lost process or session triggers bounded reconnects
// with exponential backoff. Reconnects publish tools only after a complete
// handshake and tools/list, and replace only the tools owned by that server.
package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/davasorus/computah/internal/core"
)

type MCPServerConfig struct {
	// stdio transport: a child process speaking JSON-RPC on stdin/stdout.
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"` // extra environment for the child (e.g. SEARXNG_URL, API keys)
	// HTTP (Streamable HTTP) transport: a URL instead of a command.
	URL string `json:"url,omitempty"`
	// Auth selects the HTTP authentication mode: "api_key", "oauth", or
	// "none". Empty preserves the legacy auto-detection: a token or
	// token_env means api_key; otherwise oauth is attempted.
	Auth     string            `json:"auth,omitempty"`
	Token    string            `json:"token,omitempty"`
	TokenEnv string            `json:"token_env,omitempty"` // environment variable that supplies the bearer token
	Headers  map[string]string `json:"headers,omitempty"`
	Insecure bool              `json:"insecure,omitempty"`  // skip TLS verify (self-signed loopback certs)
	NoPrefix bool              `json:"no_prefix,omitempty"` // register tools under their own names
	Prefer   bool              `json:"prefer,omitempty"`    // steer the model to this server in the system prompt
	// Tool policy is explicit. Server-provided annotations are hints and are
	// never trusted. ReadOnly classifies all tools as read-only and skips
	// their prompts. AutoApprove skips prompts without granting read-only or
	// plan-mode access.
	ReadOnly         bool     `json:"read_only,omitempty"`
	AutoApprove      bool     `json:"auto_approve,omitempty"`
	ReadOnlyTools    []string `json:"read_only_tools,omitempty"`
	AutoApproveTools []string `json:"auto_approve_tools,omitempty"`
	DisabledTools    []string `json:"disabled_tools,omitempty"`
	// PreferHint overrides the default (notes-server) steering text used when
	// Prefer is set, so a non-notes server (e.g. a code sandbox) can describe
	// how the model should use it. Empty = the default knowledge/notes wording.
	PreferHint string `json:"prefer_hint,omitempty"`
}

const (
	mcpCallTimeout       = 60 * time.Second
	mcpInitTimeout       = 20 * time.Second
	mcpTerminateDuration = time.Second
	// Negative disables the SDK's stream-level reconnects. The supervisor
	// owns reconnect policy so a failed call cannot start a second,
	// uncoordinated retry loop inside the SDK.
	mcpStreamMaxRetries = -1
	mcpShutdownWait     = 5 * time.Second
)

// Reconnect pacing is bounded and resets after a successful connection. A
// tool call can wake a paused supervisor for an immediate retry.
var (
	mcpReconnectBaseDelay = time.Second
	mcpReconnectMaxDelay  = 30 * time.Second
	mcpReconnectMaxTries  = 8
)

// preferredMCP names servers the model should reach for first (config
// "prefer"); surfaced in the system prompt.
var preferredMCP []string

// preferHints maps a preferred server name to custom steering text (config
// "prefer_hint"); servers without a hint use the default notes-server wording.
var preferHints map[string]string

// preferMu protects preferredMCP and preferHints. Reconnects can add a
// preferred server while turns build system prompts in other goroutines.
var preferMu sync.RWMutex

// preferSteering builds the system-prompt line(s) for preferred MCP servers.
// Servers with a custom prefer_hint get that text verbatim; the rest are
// grouped under the default knowledge/notes wording. Returns "" when no
// servers are preferred, so callers can append unconditionally.
func preferSteering() string {
	preferMu.RLock()
	names := append([]string(nil), preferredMCP...)
	hints := make(map[string]string, len(preferHints))
	for name, hint := range preferHints {
		hints[name] = hint
	}
	preferMu.RUnlock()
	if len(names) == 0 {
		return ""
	}
	var custom []string
	var defaults []string
	for _, name := range names {
		if h, ok := hints[name]; ok {
			custom = append(custom, "\n\nThe \""+name+"\" server is connected: "+h)
		} else {
			defaults = append(defaults, name)
		}
	}
	var s string
	if len(defaults) > 0 {
		s += "\n\nA knowledge/notes server is connected as \"" + strings.Join(defaults, ", ") +
			"\": for anything involving the user's notes, knowledge base, decisions, or documentation — recording OR retrieving — " +
			"prefer its tools over writing files. Search it before assuming something isn't recorded; record durable decisions there when finishing significant work."
	}
	for _, c := range custom {
		s += c
	}
	return s
}

// snapshotBuiltinTools records non-MCP tool names so no_prefix registration
// can avoid clobbering a built-in.
func snapshotBuiltinTools() {
	snapshotBuiltinToolsForRuntime(DefaultRuntime())
}

func snapshotBuiltinToolsForRuntime(rt *Runtime) {
	names := map[string]bool{}
	for _, t := range rt.ToolRegistry().snapshot() {
		names[t.Name] = true
	}
	rt.builtinMu.Lock()
	rt.builtinToolNames = names
	rt.builtinMu.Unlock()
}

func isBuiltinToolName(name string) bool {
	return isBuiltinToolNameForRuntime(DefaultRuntime(), name)
}

func isBuiltinToolNameForRuntime(rt *Runtime, name string) bool {
	if rt == nil {
		rt = DefaultRuntime()
	}
	rt.builtinMu.RLock()
	defer rt.builtinMu.RUnlock()
	return rt.builtinToolNames[name]
}

type mcpReconnectRequest struct {
	generation uint64
	session    *mcp.ClientSession
}

// mcpServer is one supervised MCP server. Its session and process may be
// replaced after a reconnect, so callers must hold mu when reading or changing
// them. The supervisor owns reconnects; stop is safe to call from any
// goroutine and causes the supervisor to exit.
type mcpServer struct {
	name    string
	owner   string
	rt      *Runtime
	cfg     MCPServerConfig
	session *mcp.ClientSession
	cmd     *exec.Cmd
	// processCancel ends the stdio process tree independently of the
	// short-lived handshake context. It is nil for HTTP transports.
	processCancel context.CancelFunc
	untrack       func()
	// sessionDone closes when the current session's transport exits.
	sessionDone chan struct{}

	mu                sync.Mutex
	stopping          bool
	supervisorStarted bool
	preferRecorded    bool
	stopCh            chan struct{}
	doneCh            chan struct{}
	sessionGeneration uint64
	reconnectPending  bool
	reconnectRequest  mcpReconnectRequest
	wakeCh            chan struct{}
	stopOnce          sync.Once

	// connectMu serializes connection attempts. mu also protects the active
	// attempt so stop can cancel an in-flight handshake and kill its process
	// tree before it becomes the published session.
	connectMu            sync.Mutex
	attemptCancel        context.CancelFunc
	attemptProcessCancel context.CancelFunc
	attemptCmd           *exec.Cmd
	attemptUntrack       func()
	attemptDone          chan struct{}
}

// originBoundTransport attaches static headers only to requests that remain
// on the configured MCP origin. The SDK takes auth via a custom HTTPClient,
// not a header map. Cross-origin redirects must not receive bearer tokens or
// configured custom headers.
type originBoundTransport struct {
	base    http.RoundTripper
	headers map[string]string
	origin  string
}

func (t *originBoundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if sameOrigin(req.URL, t.origin) {
		for k, v := range t.headers {
			req.Header.Set(k, v)
		}
	} else {
		req.Header.Del("Authorization")
		for k := range t.headers {
			req.Header.Del(k)
		}
	}
	return t.base.RoundTrip(req)
}

func sameOrigin(u *url.URL, origin string) bool {
	if u == nil {
		return false
	}
	want, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, want.Scheme) &&
		strings.EqualFold(u.Hostname(), want.Hostname()) &&
		effectivePort(u) == effectivePort(want)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func toolNameListed(list []string, names ...string) bool {
	for _, name := range names {
		for _, candidate := range list {
			if name == candidate {
				return true
			}
		}
	}
	return false
}

// mcpToolPolicy returns whether a server tool may be called, whether it is
// explicitly classified read-only, and whether it was explicitly approved
// without a prompt. Server annotations are deliberately not consulted:
// they are untrusted hints.
func mcpToolPolicy(cfg MCPServerConfig, remoteName, localName string) (bool, bool, bool) {
	if toolNameListed(cfg.DisabledTools, remoteName, localName) {
		return false, false, false
	}
	readOnly := cfg.ReadOnly || toolNameListed(cfg.ReadOnlyTools, remoteName, localName)
	autoApprove := cfg.AutoApprove || toolNameListed(cfg.AutoApproveTools, remoteName, localName)
	return true, readOnly, autoApprove
}

// startMCPServers connects every configured server, registers its tools, and
// returns a shutdown func. Initial connections are synchronous so MCP tools
// exist before command tools are loaded (the shadow check must see them).
// After the initial pass, each server is supervised independently: a failed
// connection, process exit, or lost session triggers bounded reconnects.
func startMCPServers(cfgs map[string]MCPServerConfig) func() {
	return startMCPServersForRuntime(DefaultRuntime(), cfgs)
}

// startMCPServersForRuntime binds MCP tools and approvals to one Runtime.
func startMCPServersForRuntime(rt *Runtime, cfgs map[string]MCPServerConfig) func() {
	servers := make([]*mcpServer, 0, len(cfgs))
	connected := 0
	for name, cfg := range cfgs {
		srv := newMCPServerForRuntime(rt, name, cfg)
		servers = append(servers, srv)
		count, err := srv.connect()
		initialConnected := err == nil
		if err != nil {
			if isMCPOAuthActionRequired(err) {
				emitLine(fmt.Sprintf("mcp: %s: %v", name, err))
			} else {
				emitLine(fmt.Sprintf("mcp: %s: %v (continuing; reconnect enabled)", name, err))
			}
		} else {
			connected++
			srv.announceConnected(count)
		}
		go srv.supervise(initialConnected)
	}
	if connected > 0 {
		rt.ToolRegistry().buildSchemas()
	}
	return func() {
		done := make(chan struct{})
		go func() {
			for _, s := range servers {
				s.stop()
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(mcpShutdownWait):
			emitLine("mcp: shutdown timed out; some server processes may remain")
		}
	}
}

// newMCPServer builds a supervisor. Session and process fields stay nil until
// the first successful connection.
func newMCPServer(name string, cfg MCPServerConfig) *mcpServer {
	return newMCPServerForRuntime(DefaultRuntime(), name, cfg)
}

func newMCPServerForRuntime(rt *Runtime, name string, cfg MCPServerConfig) *mcpServer {
	if rt == nil {
		rt = DefaultRuntime()
	}
	return &mcpServer{
		name:   name,
		owner:  "mcp:" + name,
		rt:     rt,
		cfg:    cfg,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
		wakeCh: make(chan struct{}, 1),
	}
}

// startMCPServer performs one synchronous connection. It is used by tests and
// by the supervised startup path. The caller owns stop.
func startMCPServer(name string, cfg MCPServerConfig) (*mcpServer, int, error) {
	srv := newMCPServer(name, cfg)
	count, err := srv.connect()
	if err != nil {
		return nil, 0, err
	}
	return srv, count, nil
}

// supervise reconnects a failed server with bounded exponential backoff. The
// initial connection has already happened when this starts. A successful
// connection resets the backoff.
func (s *mcpServer) supervise(initialConnected bool) {
	s.mu.Lock()
	s.supervisorStarted = true
	s.mu.Unlock()
	defer close(s.doneCh)
	connected := initialConnected
	attempt := 0
	for {
		if s.isStopping() {
			return
		}
		if connected {
			session, generation := s.currentSession()
			if session == nil {
				connected = false
			} else if !s.awaitDisconnect(session, generation) {
				return
			} else {
				if s.isStopping() {
					return
				}
				connected = false
				attempt = 0
				s.emitf("mcp: %s: connection lost; reconnecting", s.name)
			}
		}
		if attempt >= mcpReconnectMaxTries {
			s.emitf("mcp: %s: unavailable after %d attempts; retry requested on next tool call", s.name, attempt)
			select {
			case <-s.stopCh:
				return
			case <-s.wakeCh:
				if s.isStopping() {
					return
				}
				s.clearReconnectRequest()
				attempt = 0
				continue
			}
		}
		attempt++
		delay := s.backoffDelay(attempt)
		select {
		case <-s.stopCh:
			return
		case <-s.wakeCh:
			if s.isStopping() {
				return
			}
			s.clearReconnectRequest()
		case <-time.After(delay):
		}
		count, err := s.connect()
		if err != nil {
			if isMCPOAuthActionRequired(err) {
				// Never launch a browser or spend retries on an authentication
				// failure. The user signs in with a separate command; a later
				// tool call can wake the supervisor to reload the credentials.
				s.emitf("mcp: %s: %v", s.name, err)
				attempt = 0
				select {
				case <-s.stopCh:
					return
				case <-s.wakeCh:
					if s.isStopping() {
						return
					}
					s.clearReconnectRequest()
					continue
				}
			}
			s.emitf("mcp: %s: %v (retry %d/%d)", s.name, err, attempt, mcpReconnectMaxTries)
			continue
		}
		attempt = 0
		connected = true
		s.announceConnected(count)
	}
}

// currentSession returns a consistent session and generation pair.
func (s *mcpServer) currentSession() (*mcp.ClientSession, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session, s.sessionGeneration
}

// awaitDisconnect blocks until the observed session exits, a tool call reports
// a broken connection for that session, or shutdown starts. It returns false
// only when the supervisor must stop. Wakes that target an old generation are
// consumed and ignored, so stale failures cannot reconnect a replacement.
func (s *mcpServer) awaitDisconnect(session *mcp.ClientSession, generation uint64) bool {
	s.mu.Lock()
	done := s.sessionDone
	stopCh := s.stopCh
	wakeCh := s.wakeCh
	s.mu.Unlock()
	if done == nil {
		return true
	}
	for {
		select {
		case <-stopCh:
			return false
		case <-done:
			return true
		case <-wakeCh:
			if s.consumeReconnect(session, generation) {
				return true
			}
			if s.isStopping() {
				return false
			}
		}
	}
}

func (s *mcpServer) clearReconnectRequest() {
	s.mu.Lock()
	s.reconnectPending = false
	s.reconnectRequest = mcpReconnectRequest{}
	s.mu.Unlock()
}

func (s *mcpServer) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

func (s *mcpServer) announceConnected(count int) {
	s.emitf("mcp: %s connected — %d tool(s) registered", s.name, count)
}

func (s *mcpServer) emitf(format string, args ...any) {
	emitLine(core.LogSafe(fmt.Sprintf(format, args...)))
}

func (s *mcpServer) backoffDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := mcpReconnectBaseDelay
	for i := 1; i < attempt && delay < mcpReconnectMaxDelay; i++ {
		delay *= 2
		if delay > mcpReconnectMaxDelay {
			delay = mcpReconnectMaxDelay
		}
	}
	if delay > mcpReconnectMaxDelay {
		delay = mcpReconnectMaxDelay
	}
	return delay
}

// requestReconnect wakes a supervisor that is waiting on a dead session or
// has exhausted its bounded retries. It never blocks a tool call. The failed
// session and the generation observed by the caller identify the request;
// failures for a session that has already been replaced are ignored.
func (s *mcpServer) requestReconnect(failed *mcp.ClientSession, generation uint64) {
	if s == nil || RuntimeStopped() {
		return
	}
	s.mu.Lock()
	if s.stopping || generation != s.sessionGeneration {
		s.mu.Unlock()
		return
	}
	if failed != nil && s.session != failed {
		s.mu.Unlock()
		return
	}
	s.reconnectPending = true
	s.reconnectRequest = mcpReconnectRequest{generation: generation, session: failed}
	wakeCh := s.wakeCh
	s.mu.Unlock()
	if wakeCh != nil {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
}

// consumeReconnect applies a wake observed for session/generation. Stale
// signals left by an older session are consumed and ignored.
func (s *mcpServer) consumeReconnect(session *mcp.ClientSession, generation uint64) bool {
	s.mu.Lock()
	req := s.reconnectRequest
	pending := s.reconnectPending
	s.reconnectPending = false
	s.reconnectRequest = mcpReconnectRequest{}
	s.mu.Unlock()
	return pending && req.generation == generation && req.session == session
}

func (s *mcpServer) reconnectPendingNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reconnectPending
}

// recordPreference adds a preferred server to the system-prompt steering
// exactly once, even across reconnects.
func (s *mcpServer) recordPreference() {
	if !s.cfg.Prefer {
		return
	}
	s.mu.Lock()
	if s.preferRecorded {
		s.mu.Unlock()
		return
	}
	s.preferRecorded = true
	s.mu.Unlock()
	preferMu.Lock()
	preferredMCP = append(preferredMCP, s.name)
	if strings.TrimSpace(s.cfg.PreferHint) != "" {
		if preferHints == nil {
			preferHints = map[string]string{}
		}
		preferHints[s.name] = strings.TrimSpace(s.cfg.PreferHint)
	}
	preferMu.Unlock()
}

// mcpTransport builds one transport. The stdio command is fresh for each
// attempt because exec.Cmd cannot be reused after it exits. The process
// context survives until the session is replaced or the server stops; the
// handshake has a separate, shorter attempt context.
func (s *mcpServer) configSnapshot() MCPServerConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.cfg
	cfg.Args = append([]string(nil), s.cfg.Args...)
	cfg.ReadOnlyTools = append([]string(nil), s.cfg.ReadOnlyTools...)
	cfg.AutoApproveTools = append([]string(nil), s.cfg.AutoApproveTools...)
	cfg.DisabledTools = append([]string(nil), s.cfg.DisabledTools...)
	if s.cfg.Env != nil {
		cfg.Env = make(map[string]string, len(s.cfg.Env))
		for k, v := range s.cfg.Env {
			cfg.Env[k] = v
		}
	}
	if s.cfg.Headers != nil {
		cfg.Headers = make(map[string]string, len(s.cfg.Headers))
		for k, v := range s.cfg.Headers {
			cfg.Headers[k] = v
		}
	}
	return cfg
}

// setConfig replaces the server config for a subsequent connection attempt.
// A running supervisor picks it up only at the next attempt.
func (s *mcpServer) setConfig(cfg MCPServerConfig) {
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
}

// MCPBearerToken resolves a configured literal token or a token read from
// the named environment variable. TokenEnv keeps the secret out of config
// files and shell history. A configured variable must exist and be non-empty.
func MCPBearerToken(cfg MCPServerConfig) (string, error) {
	if cfg.TokenEnv == "" {
		return cfg.Token, nil
	}
	token, ok := os.LookupEnv(cfg.TokenEnv)
	if !ok || token == "" {
		return "", fmt.Errorf("MCP server token environment variable %q is not set", cfg.TokenEnv)
	}
	return token, nil
}

// EffectiveAuthMode resolves the configured HTTP authentication mode.
// Explicit auth values are api_key, oauth, and none. An empty value keeps
// legacy behavior: token or token_env selects api_key; otherwise OAuth is
// attempted for URL servers.
func (c MCPServerConfig) EffectiveAuthMode() string {
	switch normalizeMCPAuthMode(c.Auth) {
	case "api_key":
		return "api_key"
	case "oauth":
		return "oauth"
	case "none":
		return "none"
	}
	if c.Token != "" || c.TokenEnv != "" {
		return "api_key"
	}
	return "oauth"
}

func normalizeMCPAuthMode(mode string) string {
	return strings.ToLower(strings.TrimSpace(mode))
}

func validMCPAuthMode(mode string) bool {
	switch normalizeMCPAuthMode(mode) {
	case "", "api_key", "oauth", "none":
		return true
	}
	return false
}

func (s *mcpServer) mcpTransport(processCtx context.Context) (mcp.Transport, *exec.Cmd, error) {
	cfg := s.configSnapshot()
	switch {
	case cfg.URL != "":
		headers := map[string]string{}
		for k, v := range cfg.Headers {
			headers[k] = v
		}
		if cfg.EffectiveAuthMode() == "api_key" {
			token, err := MCPBearerToken(cfg)
			if err != nil {
				return nil, nil, err
			}
			if token != "" {
				headers["Authorization"] = "Bearer " + token
			}
		} else {
			// An explicit non-api_key mode must never send credentials from
			// an inherited token, token_env, or Authorization header.
			delete(headers, "Authorization")
			if cfg.EffectiveAuthMode() == "none" {
				for key := range headers {
					if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "X-API-Key") {
						delete(headers, key)
					}
				}
			}
		}
		base := http.DefaultTransport.(*http.Transport).Clone()
		if cfg.Insecure {
			base.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
		httpClient := &http.Client{
			Timeout:   mcpCallTimeout + 30*time.Second, // room for long SSE streams
			Transport: &originBoundTransport{base: base, headers: headers, origin: cfg.URL},
		}
		oauthHandler, err := oauthHandlerForServer(s.name, cfg)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.StreamableClientTransport{
			Endpoint:   strings.TrimRight(cfg.URL, "/"),
			HTTPClient: httpClient,
			// Some MCP servers are request-response and don't properly serve
			// the optional standalone SSE GET stream; leaving it on caused the
			// session to tear down between calls ("Server not initialized" on
			// every tool call after connect). We don't need server-initiated
			// messages, so disable it.
			DisableStandaloneSSE: true,
			MaxRetries:           mcpStreamMaxRetries,
			OAuthHandler:         oauthHandler,
		}, nil, nil
	case cfg.Command != "":
		// CommandTransport does not set cmd.Cancel. Build the command with
		// a context so setProcessGroup can attach its process-tree killer;
		// Go rejects a Cancel function on a command created by exec.Command.
		cmd := exec.CommandContext(processCtx, cfg.Command, cfg.Args...)
		if len(cfg.Env) > 0 {
			cmd.Env = commandEnvironment()
			for k, v := range cfg.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		setProcessGroup(cmd)
		return &mcp.CommandTransport{
			Command:           cmd,
			TerminateDuration: mcpTerminateDuration,
		}, cmd, nil
	default:
		return nil, nil, fmt.Errorf("server needs either a command (stdio) or a url (http)")
	}
}

// connect establishes one session, discovers tools, and publishes them only
// after the full handshake and tools/list succeed. A failed attempt leaves
// the previous session and registered tools untouched. Attempts are
// serialized so a tool-call wake cannot create overlapping supervisors.
func (s *mcpServer) connect() (int, error) {
	s.connectMu.Lock()
	defer s.connectMu.Unlock()

	attemptCtx, cancelAttempt := context.WithCancel(RuntimeContext())
	processCtx, cancelProcess := context.WithCancel(RuntimeContext())

	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		cancelAttempt()
		cancelProcess()
		return 0, errMCPStopped
	}
	attemptDone := make(chan struct{})
	s.attemptCancel, s.attemptProcessCancel, s.attemptDone = cancelAttempt, cancelProcess, attemptDone
	s.mu.Unlock()

	var untrack func()
	processTransferred := false
	defer func() {
		cancelAttempt()
		if !processTransferred {
			// Failed HTTP attempts have no process. A stdio attempt must
			// not leave its child tree behind.
			cancelProcess()
			if untrack != nil {
				untrack()
			}
		}
		s.mu.Lock()
		if s.attemptDone == attemptDone {
			s.attemptCancel, s.attemptProcessCancel = nil, nil
			s.attemptCmd, s.attemptUntrack, s.attemptDone = nil, nil, nil
			close(attemptDone)
		}
		s.mu.Unlock()
	}()

	transport, cmd, err := s.mcpTransport(processCtx)
	if err != nil {
		return 0, err
	}
	var cmdCancel context.CancelFunc
	if cmd != nil {
		cmdCancel = cancelProcess
	} else {
		cancelProcess()
	}
	if cmd != nil {
		untrack = trackProcessTree(cancelProcess)
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			terminateMCPCommand(cmd)
			return 0, errMCPStopped
		}
		s.attemptCmd, s.attemptUntrack = cmd, untrack
		s.mu.Unlock()
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1.0"}, &mcp.ClientOptions{
		KeepAlive:                 30 * time.Second,
		KeepAliveFailureThreshold: 2,
	})
	ctx, cancel := context.WithTimeout(attemptCtx, mcpInitTimeout)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		terminateMCPCommand(cmd)
		return 0, fmt.Errorf("connect: %w", err)
	}
	listCtx, listCancel := context.WithTimeout(attemptCtx, mcpInitTimeout)
	defer listCancel()
	res, err := session.ListTools(listCtx, nil)
	if err != nil {
		_ = session.Close()
		terminateMCPCommand(cmd)
		return 0, fmt.Errorf("tools/list: %w", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = session.Wait()
	}()

	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		_ = session.Close()
		terminateMCPCommand(cmd)
		return 0, errMCPStopped
	}
	oldSession, oldCmd := s.session, s.cmd
	oldProcessCancel, oldUntrack := s.processCancel, s.untrack
	s.session, s.cmd = session, cmd
	s.processCancel, s.untrack, s.sessionDone = cmdCancel, untrack, done
	// Failures observed for the old session are satisfied by this publish.
	s.sessionGeneration++
	s.reconnectPending = false
	s.reconnectRequest = mcpReconnectRequest{}
	processTransferred = true
	s.mu.Unlock()

	s.publishTools(res.Tools)
	s.recordPreference()

	if oldSession != nil {
		_ = oldSession.Close()
	}
	if oldProcessCancel != nil {
		oldProcessCancel()
	}
	if oldCmd != nil {
		terminateMCPCommand(oldCmd)
	}
	if oldUntrack != nil {
		oldUntrack()
	}
	return len(res.Tools), nil
}

var errMCPStopped = errors.New("mcp server stopped during connect")

// publishTools replaces this server's old tool names atomically. The
// server-provided list is authoritative for this server only; tools owned by
// built-ins, command tools, and other MCP servers are untouched. Names that
// collide with another provider are skipped without perturbing that provider
// or this server's previously healthy names. If shutdown races the publish,
// the newly published tools are removed again.
func (s *mcpServer) publishTools(tools []*mcp.Tool) {
	defs := make([]Tool, 0, len(tools))
	readOnly := map[string]bool{}
	skipped := map[string]bool{}
	for _, t := range tools {
		mcpTool := t.Name
		local := s.name + "_" + t.Name
		if s.cfg.NoPrefix {
			local = t.Name
			if isBuiltinToolNameForRuntime(s.rt, local) { // never clobber a built-in
				local = s.name + "_" + t.Name
			}
		}
		desc := t.Description
		if desc == "" {
			desc = "MCP tool " + mcpTool + " from server " + s.name + "."
		}
		allowed, ro, autoApprove := mcpToolPolicy(s.cfg, mcpTool, local)
		if !allowed {
			continue
		}
		if !s.rt.ToolRegistry().canClaim(s.owner, local) {
			skipped[local] = true
			continue
		}
		remoteName := mcpTool
		localName := local
		serverName := s.name
		server := s
		schema := toSchemaMap(t.InputSchema)
		defs = append(defs, Tool{
			Name:      local,
			Desc:      desc,
			RawSchema: schema,
			Handler: func(sb *Sandbox, a toolArgs) string {
				rt := a.runtime()
				if !autoApprove && !assumeYes {
					detail := fmt.Sprintf("MCP tool %s from server %s", remoteName, serverName)
					emitLineC(cCyan, "  ⚙ "+core.LogSafe(localName)+": "+core.LogSafe(detail))
					notifyApproval("MCP tool: " + localName)
					argsJSON, _ := json.Marshal(a.public())
					if rt.Approvals().requestWithoutAlways("call MCP tool "+remoteName+" from "+serverName+"?\n"+string(argsJSON), localName) == approveDeny {
						return "User declined to call the MCP tool " + localName + "."
					}
				}
				return server.callToolContext(a.context(), remoteName, a.public())
			},
		})
		readOnly[local] = ro
	}

	skippedByRegistry := s.rt.ToolRegistry().replaceOwned(s.owner, defs, readOnly)
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		s.rt.ToolRegistry().unregisterOwned(s.owner)
	}
	for _, name := range skippedByRegistry {
		if !skipped[name] {
			s.emitf("mcp: %s: tool %s is already provided by another tool owner; skipped", s.name, name)
		}
	}
}

// callTool proxies a model tool call to the server and flattens the result's
// content into the plain string the loop expects.
func (s *mcpServer) callTool(tool string, args map[string]any) string {
	return s.callToolContext(RuntimeContext(), tool, args)
}

func (s *mcpServer) callToolContext(parent context.Context, tool string, args map[string]any) string {
	if args == nil {
		args = map[string]any{}
	}
	s.mu.Lock()
	session := s.session
	generation := s.sessionGeneration
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		return "ERROR: MCP server " + s.name + " is shutting down."
	}
	if session == nil {
		s.requestReconnect(nil, generation)
		return "ERROR: MCP server " + s.name + " is disconnected; reconnect requested. Retry after it reconnects."
	}
	ctx, cancel := operationContextFrom(parent, mcpCallTimeout)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		// A tool call error is a transport/protocol failure, not a tool-level
		// error (those arrive in res.IsError). Ask the supervisor to replace
		// the session. HTTP servers without a standalone SSE stream cannot
		// otherwise notice a server restart.
		s.requestReconnect(session, generation)
		return "ERROR: " + err.Error()
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(tc.Text)
		}
	}
	out := b.String()
	if out == "" {
		out = "(no text content returned)"
	}
	if res.IsError {
		return "ERROR: " + out
	}
	return out
}

// stop shuts down the supervisor, closes the active session, terminates the
// stdio process tree, and removes only this server's registered tools. It is
// idempotent and safe while a reconnect is in flight. A zero-value server
// (used in process-lifecycle tests) has no supervisor channels.
func (s *mcpServer) stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopping = true
		session, cmd := s.session, s.cmd
		processCancel, untrack := s.processCancel, s.untrack
		attemptCancel := s.attemptCancel
		attemptProcessCancel := s.attemptProcessCancel
		attemptCmd, attemptUntrack := s.attemptCmd, s.attemptUntrack
		attemptDone := s.attemptDone
		supervisorStarted := s.supervisorStarted
		stopCh, doneCh := s.stopCh, s.doneCh
		s.mu.Unlock()

		if stopCh != nil {
			close(stopCh)
		}
		if attemptCancel != nil {
			attemptCancel()
		}
		if attemptProcessCancel != nil {
			attemptProcessCancel()
		}
		if session != nil {
			_ = session.Close()
		}
		if processCancel != nil {
			processCancel()
		}
		terminateMCPCommand(cmd)
		terminateMCPCommand(attemptCmd)
		if untrack != nil {
			untrack()
		}
		if attemptUntrack != nil {
			attemptUntrack()
		}
		if s.owner != "" {
			s.rt.ToolRegistry().unregisterOwned(s.owner)
		}
		if attemptDone != nil {
			select {
			case <-attemptDone:
			case <-time.After(mcpShutdownWait):
			}
		}
		if supervisorStarted && doneCh != nil {
			select {
			case <-doneCh:
			case <-time.After(mcpShutdownWait):
			}
		}
	})
}

// toSchemaMap normalizes the SDK's InputSchema (typed as any; often a
// *jsonschema.Schema) into the map[string]any the registry sends the model.
func toSchemaMap(schema any) map[string]any {
	if m, ok := schema.(map[string]any); ok {
		return m
	}
	if schema != nil {
		if data, err := json.Marshal(schema); err == nil {
			var m map[string]any
			if json.Unmarshal(data, &m) == nil && len(m) > 0 {
				return m
			}
		}
	}
	return map[string]any{"type": "object"}
}
