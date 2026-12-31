// Package config owns the persisted user configuration model.
//
// It reads and writes ~/.agent/config.json, validates values, and applies
// redaction for diagnostics. It has no dependency on the agent runtime.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// Config holds all optional settings from ~/.agent/config.json.
type Config struct {
	URL               string                     `json:"url,omitempty"`
	APIKey            string                     `json:"api_key,omitempty"` // Bearer token for authenticated endpoints (cloud/proxied OpenAI-compatible); empty for local servers
	Model             string                     `json:"model,omitempty"`
	CompactTokens     int                        `json:"compact_tokens,omitempty"`
	CommandTimeoutSec int                        `json:"command_timeout_sec,omitempty"`   // run_command limit (default 300)
	ShellEnv          string                     `json:"shell_env,omitempty"`             // login (default) captures the login-shell environment once; inherit uses the process environment
	MaxTokens         int                        `json:"max_tokens,omitempty"`            // per-generation cap (default 8192)
	MaxTurnIters      int                        `json:"max_turn_iters,omitempty"`        // hard per-turn tool-call budget (default 40)
	Protected         []string                   `json:"protected,omitempty"`             // extra write-protected glob patterns (e.g. ".env", "secrets/*")
	ContextV2         *bool                      `json:"context_v2,omitempty"`            // distilled per-turn wire context; nil = on, false = opt out
	BudgetMinutes     int                        `json:"budget_minutes,omitempty"`        // warn when a session exceeds this wall-clock (0 = off)
	BudgetKTokens     int                        `json:"budget_ktokens,omitempty"`        // warn when generated+reasoning tokens exceed this many thousand (0 = off)
	VerifyCommand     string                     `json:"verify_command,omitempty"`        // e.g. "go build ./... && go test ./..."
	AuxModel          string                     `json:"aux_model,omitempty"`             // smaller model for compaction/titles/commit messages
	PlanModel         string                     `json:"plan_model,omitempty"`            // stronger model for /plan turns; falls back to the main model when unset
	FastModel         string                     `json:"fast_model,omitempty"`            // cheaper/faster model for trivial follow-up turns (empty = always use the main model)
	ReadOnlyTools     []string                   `json:"read_only_tools,omitempty"`       // command tool names explicitly classified as read-only
	AutoApproveTools  []string                   `json:"auto_approve_tools,omitempty"`    // command tool names approved without a prompt
	PriceInPerM       float64                    `json:"price_in_per_m,omitempty"`        // USD per 1M input (prompt) tokens — enables session cost in /stats (0 = off, e.g. local)
	PriceOutPerM      float64                    `json:"price_out_per_m,omitempty"`       // USD per 1M output (generated+reasoning) tokens
	EmbedModel        string                     `json:"embed_model,omitempty"`           // embedding model id — enables semantic code_search
	ReasoningEffort   string                     `json:"reasoning_effort,omitempty"`      // low|medium|high — thinking budget for normal turns
	PlanEffort        string                     `json:"plan_reasoning_effort,omitempty"` // thinking budget for /plan turns (deep thinking earns its time there)
	NotifySec         *int                       `json:"notify_sec,omitempty"`            // toast+bell for turns longer than this (default 10; 0 = off)
	NoCheckpoints     bool                       `json:"no_checkpoints,omitempty"`        // disable per-turn git snapshots
	Hooks             map[string]string          `json:"hooks,omitempty"`                 // post_edit ($COMPUTAH_HOOK_FILE), pre_command ($COMPUTAH_HOOK_CMD), post_turn
	MCPServers        map[string]MCPServerConfig `json:"mcp_servers,omitempty"`
	MaxFixAttempts    int                        `json:"max_fix_attempts,omitempty"`    // verify-loop fix retries (default 2)
	ChatRetryAttempts int                        `json:"chat_retry_attempts,omitempty"` // streamChat retry attempts on transient failure (default 2)
	CapNudgeLimit     int                        `json:"cap_nudge_limit,omitempty"`     // cap-stall recovery nudges per turn (default 2)
	ResumeTail        int                        `json:"resume_tail,omitempty"`         // messages restored by -resume (default 30)
	SubtaskMaxDepth   int                        `json:"subtask_max_depth,omitempty"`   // subtask nesting cap (default 1)
	ContextV2Budget   int                        `json:"context_v2_budget,omitempty"`   // v2 distilled-context token budget (default 6000)
	ContextV2Window   int                        `json:"context_v2_window,omitempty"`   // v2 recent-dialogue message window (default 12)
}

// MCPServerConfig configures one MCP server transport and its tool policy.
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

// Path returns the absolute path to ~/.agent/config.json. It creates no files.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agent", "config.json"), nil
}

// Load reads and parses the config at Path. A missing file is not an error:
// it returns a zero Config and found=false. A malformed file is reported with
// its byte offset. Startup and the config command share this fail-closed
// behavior.
func Load() (cfg Config, found bool, err error) {
	p, err := Path()
	if err != nil {
		return Config{}, false, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, true, ParseError(p, err)
	}
	return cfg, true, nil
}

// ParseError adds the byte offset for JSON syntax and type errors so a user
// can find the bad byte in a hand-edited config.
func ParseError(path string, err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Errorf("parse %s at byte %d: %w", path, syntax.Offset, err)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Errorf("parse %s at byte %d: %w", path, typeErr.Offset, err)
	}
	return fmt.Errorf("parse %s: %w", path, err)
}

// Save writes cfg to Path as indented JSON, creating ~/.agent if needed. Every
// existing file is copied to <path>.bak before the rewrite, so an overwrite
// cannot silently discard secrets or unmodeled keys. It returns the backup
// path when one was made (else "").
func Save(cfg Config) (backup string, err error) {
	p, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	// Back up first if the target exists. This covers both model-known keys
	// and unknown keys: --force must never lose a user's API key.
	if existing, readErr := os.ReadFile(p); readErr == nil {
		backup = p + ".bak"
		if err := os.WriteFile(backup, existing, 0o600); err != nil {
			return "", fmt.Errorf("backup: %w", err)
		}
	} else if !os.IsNotExist(readErr) {
		return "", fmt.Errorf("read existing config: %w", readErr)
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return backup, err
	}
	if err := WriteFile(p, out); err != nil {
		return backup, err
	}
	return backup, nil
}

// Redacted returns a copy safe for diagnostic output. Secrets are replaced
// rather than removed so the user can see that a value is set.
func Redacted(cfg Config) Config {
	if cfg.APIKey != "" {
		cfg.APIKey = "[redacted]"
	}
	if cfg.MCPServers == nil {
		return cfg
	}
	servers := make(map[string]MCPServerConfig, len(cfg.MCPServers))
	for name, server := range cfg.MCPServers {
		if server.Token != "" {
			server.Token = "[redacted]"
		}
		if server.TokenEnv != "" {
			server.TokenEnv = "[redacted]"
		}
		if len(server.Headers) > 0 {
			headers := make(map[string]string, len(server.Headers))
			for key := range server.Headers {
				headers[key] = "[redacted]"
			}
			server.Headers = headers
		}
		if server.Args != nil {
			server.Args = append([]string(nil), server.Args...)
		}
		if server.Env != nil {
			env := make(map[string]string, len(server.Env))
			for key, value := range server.Env {
				env[key] = value
			}
			server.Env = env
		}
		if server.ReadOnlyTools != nil {
			server.ReadOnlyTools = append([]string(nil), server.ReadOnlyTools...)
		}
		if server.AutoApproveTools != nil {
			server.AutoApproveTools = append([]string(nil), server.AutoApproveTools...)
		}
		if server.DisabledTools != nil {
			server.DisabledTools = append([]string(nil), server.DisabledTools...)
		}
		servers[name] = server
	}
	cfg.MCPServers = servers
	return cfg
}

// KnownKeys returns the set of JSON keys the Config struct understands.
func KnownKeys() map[string]bool {
	known := map[string]bool{}
	t := reflect.TypeOf(Config{})
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.SplitN(tag, ",", 2)[0]
		if name != "" {
			known[name] = true
		}
	}
	return known
}

// UnknownKeys returns any top-level keys present in the on-disk config that
// the Config struct does not model: hand-added comment keys ("// ..."), or
// fields from a newer or older version. Used to decide whether a rewrite
// would lose information and therefore needs a backup first.
func UnknownKeys(data []byte) []string {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	known := KnownKeys()
	var unknown []string
	for k := range raw {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// MCPBearerToken resolves a configured literal token or a token read from the
// named environment variable. TokenEnv keeps the secret out of config files
// and shell history. A configured variable must exist and be non-empty.
func (c MCPServerConfig) MCPBearerToken() (string, error) {
	if c.TokenEnv == "" {
		return c.Token, nil
	}
	token, ok := os.LookupEnv(c.TokenEnv)
	if !ok || token == "" {
		return "", fmt.Errorf("MCP server token environment variable %q is not set", c.TokenEnv)
	}
	return token, nil
}

// EffectiveAuthMode resolves the configured HTTP authentication mode.
// Explicit auth values are api_key, oauth, and none. An empty value keeps
// legacy behavior: token or token_env selects api_key; otherwise OAuth is
// attempted for URL servers.
func (c MCPServerConfig) EffectiveAuthMode() string {
	switch normalizeAuthMode(c.Auth) {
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

func normalizeAuthMode(mode string) string {
	return strings.ToLower(strings.TrimSpace(mode))
}

func validAuthMode(mode string) bool {
	switch normalizeAuthMode(mode) {
	case "", "api_key", "oauth", "none":
		return true
	}
	return false
}
