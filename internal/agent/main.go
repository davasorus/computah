// A tool-calling coding agent in pure Go (stdlib only), speaking the
// OpenAI-compatible chat completions API. Works with LM Studio, llama.cpp's
// llama-server, vLLM, Ollama's /v1 endpoint, or any other OpenAI-compatible
// server.
//
// v7 design philosophy — built for a capable model (Gemma 4 12B class):
//   - Trust the model: minimal system prompt (identity, workdir, hard rules),
//     no sampling overrides, no iteration cap, no call-pattern babysitting.
//   - Guards are tripwires, not walls: backups, empty-write rejection, the
//     repeat-call loop breaker, and y/N gating on mutating commands protect
//     against consequences without distorting what the model attempts.
//   - Close the loop against reality: a configured verify command runs after
//     any turn that modified files, and failures are fed back automatically.
//     Hooks enforce user invariants (gofmt, lint gates) without model turns.
//   - Repo-level safety: a git checkpoint before every turn, /rewind to any
//     of them, /commit with a model-written Conventional Commits message.
//   - Plan mode (/plan): read-only exploration → numbered plan → your
//     approval → execution. Cheaper to review a plan than flailed edits.
//   - Context is managed, not just accumulated: stale reads are pruned and
//     old tool outputs elided — in rare big batches, because history edits
//     invalidate the server's KV-cache prefix (see session.go).
//   - Streaming: tokens print as they generate — no dead air.
//
// Layout:
//
//	main.go     flags, config, system prompt, REPL
//	loop.go     the agent loop (runTurn), verify loop, spawn_task
//	tools.go    tool registry + handlers, command approval
//	session.go  session persistence, /compact, context management
//	api.go      OpenAI-compatible types, streaming chat, SSE parsing
//	mcp.go      MCP client (stdio transport) — external tool servers
//	eval.go     one-shot mode (-p) and the eval harness (-eval)
//	term.go     stdin ownership, colors, spinner, input reading
//
// Usage:
//
//	go run . run --url http://172.22.208.1:1235 --model google/gemma-4-12b ~/myproject
//	go run . exec "fix the failing test" --yes ~/myproject     (one-shot)
//	go run . eval evals.json --runs 3 ~/myproject              (benchmark)
//
// Common flags:
//
//	--url      base URL of the server (default: auto-detect Windows host in WSL2)
//	--model    model id (default: first non-embedding model from GET /v1/models)
//	--resume   resume a session: 'latest' or a name from /sessions
//	--yes      auto-approve mutating commands and fetches (for exec / scripts)
//	--runs     runs per eval case (default 1)
//
// ~/.agent/config.json (all optional): url, model, compact_tokens,
// command_timeout_sec, verify_command, mcp_servers.
//
// Input: single lines as usual; type """ alone to start a multi-line block
// (paste code freely), and """ alone again to send it.
//
// Trace legend:
//
//	⚙  tool call requested by the model
//	✏  file written or edited (absolute path shown)
//	✗  write/edit rejected by a guard (nothing touched disk)
//	$  command executed (auto-approved) or awaiting your y/N
//	⧉  subtask running in a fresh context
//	✓  verify command passed
package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/davasorus/computah/internal/core"
)

// ---------- Runtime state ----------
//
// Set once in main (curModel also by /model). Package-level because tool
// handlers (spawn_task) and the verify loop need the connection details but
// the Tool handler signature is deliberately just (Sandbox, args).
// Compatibility mirrors. Read through runtimeState accessors; writes go
// through the setters in runtime_state.go.
var (
	curBaseURL    string
	curModel      string
	planModel     string // config plan_model: used for plan-mode turns; empty falls back to main model
	fastModel     string // config fast_model: used for trivial follow-up turns; empty falls back to main model
	verifyCommand string // config: runs after any turn that modified files
	assumeYes     bool   // -yes: auto-approve mutating commands (non-interactive modes)
)

// ---------- AGENTS.md (per-repo agent instructions) ----------

// loadAgentsMD loads AGENTS.md from the working directory toward the Git
// root. Outside a Git repository it stops at the working directory rather
// than trusting files in parent directories.
func loadAgentsMD(workdir string) string {
	const maxFileBytes = 64 * 1024
	const maxTotalBytes = 128 * 1024

	gitRoot := ""
	for dir := workdir; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			gitRoot = dir
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}

	type chunk struct{ path, text string }
	var chunks []chunk
	total := 0
	for dir := workdir; ; dir = filepath.Dir(dir) {
		p := filepath.Join(dir, "AGENTS.md")
		if data, err := os.ReadFile(p); err == nil {
			text := strings.TrimSpace(string(data))
			if len(text) > maxFileBytes {
				text = text[:maxFileBytes] + "\n...[AGENTS.md truncated]"
			}
			if total+len(text) > maxTotalBytes {
				break
			}
			total += len(text)
			chunks = append([]chunk{{path: p, text: text}}, chunks...)
		}
		if gitRoot == "" || dir == gitRoot {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}

	var b strings.Builder
	for _, c := range chunks {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "--- %s ---\n%s", c.path, c.text)
	}
	return b.String()
}

// buildSystemPrompt assembles the full system prompt for a given working
// directory: identity + hard rules, verify-command note, AGENTS.md content,
// and current git state. Used by main, spawn_task, and the eval harness so
// every context — top-level or sub — starts from the same ground truth.
func buildSystemPrompt(root string) string {
	// Minimal core: identity, location, hard rules. Everything else — when
	// to search vs read, how to batch calls, when to verify — is the model's
	// judgment. The tool schemas carry their own usage guidance.
	s := fmt.Sprintf(
		"You are a coding agent running in a CLI on the user's machine. "+
			"Working directory: %s (relative paths resolve there; absolute paths are allowed). "+
			"Hard rules: never git push, force-push, or create/merge PRs unless the user explicitly asks; "+
			"never write empty or placeholder file content. "+
			"Otherwise, use your judgment — verify changes when it makes sense (the user approves mutating commands), "+
			"and keep responses concise. "+
			"Deliberate briefly: once you have identified a workable approach, act on it with a tool call instead of "+
			"re-examining alternatives — a wrong edit is cheap to see and fix, while extended analysis burns your generation budget. "+
			"Stay on the current task: do not expand scope mid-turn; note adjacent problems at the end instead of fixing them now. "+
			"When the user asks to open the project or a file in VS Code, use run_command with 'code .' "+
			"(the working directory) or 'code <path>'; these run without needing approval. "+
			"Git commit messages must always follow the Conventional Commits standard: "+
			"type(scope): description — types: feat, fix, docs, style, refactor, perf, test, build, ci, chore. "+
			"Use imperative mood, keep the subject under 72 characters, add a body for non-trivial changes, "+
			"and mark breaking changes with ! after the type/scope (e.g. feat(api)!: ...).", root)
	s += preferSteering()
	s += "\n\nHarness facts (your runtime, not the project): every file you write or edit is often backed up once per session " +
		"in an adjacent .bak file; a git checkpoint is often taken before each of your turns; " +
		"a verify command may run automatically after turns that modify files, feeding failures back to you; " +
		"edit results may include a diff that you should read. " +
		"Your harness may expose user commands such as /plan, /commit, or /rewind. " +
		"You cannot invoke a command unless this session supplies a tool for it; never claim to have run one."
	if verifyCommand != "" {
		s += fmt.Sprintf(
			"\n\nAfter any turn in which you modify files, the harness automatically runs `%s` "+
				"and feeds failures back to you. Fix real problems; never weaken, skip, or delete tests to make it pass.",
			verifyCommand)
	}
	if agents := loadAgentsMD(root); agents != "" {
		s += "\n\nProject instructions from AGENTS.md (apply these within the hard rules above):\n" + agents
	}
	if gc := gitContext(root); gc != "" {
		s += "\n\n" + gc
	}
	return s
}

// initPrompt drives /init: a deep repo exploration followed by creating or
// updating AGENTS.md, with Conventional Commits and ASD-STE100 Simplified
// Technical English as mandatory content.
const initPrompt = `Deeply explore this repository to build an accurate understanding before writing anything: list the directory tree, read the key files (build/module files, entry points, configs, existing docs and AGENTS.md if present), and use search_files where helpful. Take as many tool calls as you need.

Then create or update AGENTS.md in the repository root. If it already exists, read it first and update it — keep what is still accurate. The file must contain these sections:

1. Project Overview — what this repository is and does.
2. Repository Structure — each directory and its purpose.
3. Build and Test — the exact commands that build, run, and test the code.
4. Code Conventions — the style and patterns you observed, which future changes must follow.
5. Commit Messages — state that all commits MUST follow the Conventional Commits standard: format "type(scope): description"; allowed types: feat, fix, docs, style, refactor, perf, test, build, ci, chore; imperative mood; subject 72 characters or fewer; a body for non-trivial changes; "!" after the type/scope marks a breaking change.
6. Documentation Language — state that all documentation MUST be written in ASD-STE100 Simplified Technical English.

Write AGENTS.md itself — and all documentation you ever produce in this repository — in ASD-STE100 Simplified Technical English:
- Use the active voice. Use simple verb tenses.
- Write one instruction in each sentence.
- Keep sentences short: 20 words or fewer in procedures, 25 or fewer in descriptions.
- Use one term for one thing; do not vary terminology.
- Do not use vague words or unnecessary -ing forms.
- Keep each paragraph to one topic, six sentences or fewer.

When AGENTS.md is written, give a one-paragraph summary of what you recorded.`

// ---------- WSL2 host detection ----------

// windowsHostIP returns the default-gateway IP by parsing /proc/net/route.
// In WSL2 (NAT mode) the default gateway IS the Windows host.
func windowsHostIP() (string, error) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "00000000" { // default route
			continue
		}
		gw, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil {
			continue
		}
		ip := make(net.IP, 4)
		binary.LittleEndian.PutUint32(ip, uint32(gw))
		return ip.String(), nil
	}
	return "", fmt.Errorf("no default route found")
}

func isWSL() bool {
	data, err := os.ReadFile("/proc/version")
	return err == nil && strings.Contains(strings.ToLower(string(data)), "microsoft")
}

// ---------- Config file ----------

// ~/.agent/config.json persists defaults so you don't pass flags every
// launch. Command-line flags always override the file. Every field optional.
type Config struct {
	URL               string                     `json:"url,omitempty"`
	APIKey            string                     `json:"api_key,omitempty"` // Bearer token for authenticated endpoints (cloud/proxied OpenAI-compatible); empty for local servers
	Model             string                     `json:"model,omitempty"`
	CompactTokens     int                        `json:"compact_tokens,omitempty"`
	CommandTimeoutSec int                        `json:"command_timeout_sec,omitempty"`   // run_command limit (default 300)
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

// loadConfig reads the startup config. A malformed file is fatal: silently
// replacing it with zero values would disable safety settings without telling
// the user. Unknown non-comment keys are warned about but ignored.
func loadConfig() (Config, error) {
	cfg, found, err := LoadConfigFrom()
	if err != nil {
		return Config{}, err
	}
	if !found {
		return cfg, nil
	}
	p, err := ConfigPath()
	if err != nil {
		return cfg, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return cfg, nil
	}
	var unknown []string
	for _, key := range unknownConfigKeys(data) {
		if !strings.HasPrefix(key, "//") {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		core.EmitStatus("config: ignoring unknown key(s): " + strings.Join(unknown, ", "))
	}
	return cfg, nil
}

// RedactedConfig returns a copy safe for diagnostic output. Secrets are
// replaced rather than removed so the user can see that a value is set.
func RedactedConfig(cfg Config) Config {
	if cfg.APIKey != "" {
		cfg.APIKey = "[redacted]"
	}
	if cfg.MCPServers != nil {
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
			servers[name] = server
		}
		cfg.MCPServers = servers
	}
	return cfg
}

func redactedConfig(cfg Config) Config { return RedactedConfig(cfg) }

// ConfigPath returns the absolute path to the agent config file
// (~/.agent/config.json), creating no files. It is the single source of truth
// for the config location, used by both the agent and the `config` command.
func ConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agent", "config.json"), nil
}

// LoadConfigFrom reads and parses the config at ConfigPath. A missing file is
// not an error — it returns a zero Config and found=false. A malformed file is
// reported with its byte offset. Startup and the `config` command both use
// this fail-closed behavior.
func LoadConfigFrom() (cfg Config, found bool, err error) {
	p, err := ConfigPath()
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
		return Config{}, true, configParseError(p, err)
	}
	return cfg, true, nil
}

// configParseError adds the byte offset for JSON syntax and type errors so a
// user can find the bad byte in a hand-edited config.
func configParseError(path string, err error) error {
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

// configKnownKeys returns the set of json keys the Config struct understands.
func configKnownKeys() map[string]bool {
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

// unknownConfigKeys returns any top-level keys present in the on-disk config
// that the Config struct does not model — hand-added comment keys ("// ..."),
// or fields from a newer/older version. Used to decide whether a rewrite would
// lose information and therefore needs a backup first.
func unknownConfigKeys(data []byte) []string {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	known := configKnownKeys()
	var unknown []string
	for k := range raw {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// SaveConfig writes cfg to ConfigPath as indented JSON, creating ~/.agent if
// needed. Every existing file is copied to <path>.bak before the rewrite, so
// an overwrite cannot silently discard secrets or unmodeled keys. Returns the
// backup path when one was made (else "").
func SaveConfig(cfg Config) (backup string, err error) {
	p, err := ConfigPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	// Back up first if the target exists. This covers both model-known keys
	// and unknown keys: `--force` must never lose a user's API key.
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
	if err := WriteConfigFile(p, out); err != nil {
		return backup, err
	}
	return backup, nil
}

// gitContext returns a short repo-state summary for the system prompt, or ""
// if the working directory isn't a git repo. Read-only; safe at startup.
func gitContext(root string) string {
	run := func(args ...string) (string, bool) {
		r := ExecGitReadResult(root, args...)
		return strings.TrimSpace(r.Output), r.OK()
	}
	if inside, ok := run("rev-parse", "--is-inside-work-tree"); !ok || inside != "true" {
		return ""
	}
	branch, _ := run("rev-parse", "--abbrev-ref", "--short", "HEAD")
	status, _ := run("status", "--porcelain")
	var b strings.Builder
	fmt.Fprintf(&b, "Git: on branch %s", branch)
	if status == "" {
		b.WriteString(", working tree clean.")
	} else {
		n := len(strings.Split(status, "\n"))
		fmt.Fprintf(&b, ", %d file(s) with uncommitted changes.", n)
	}
	return b.String()
}

// Options carries the resolved CLI inputs from the cmd/ (Cobra) layer into the
// agent. It replaces the old flag.* globals; each field maps 1:1 to a former
// flag. PositionalRoot is the optional working-directory argument.
type Options struct {
	URL            string // --url
	Model          string // --model
	Resume         string // --resume
	Prompt         string // exec prompt (one-shot)
	Yes            bool   // --yes
	Eval           string // eval file
	ForceEval      bool   // --force
	Runs           int    // --runs
	Serve          string // --addr
	ServeWrite     bool   // --write
	Tui            bool   // --tui
	Headless       bool   // --headless
	PositionalRoot string // optional workdir arg

	// ExecOutput is "text" or "json". ExecQuiet drops non-error diagnostics.
	// MaxTurns caps model turns in a one-shot run when positive.
	ExecOutput string
	ExecQuiet  bool
	MaxTurns   int

	// Output streams the final answer for one-shot runs. Diagnostics use the
	// configured engine sink. ErrorOutput receives diagnostics; nil means stderr.
	Output      io.Writer
	ErrorOutput io.Writer

	// Presentation hooks, supplied by the cmd layer so the engine never
	// imports tui/web (which would create an import cycle). Any may be nil.
	StartDashboard    func(addr string) error
	RunTUI            func(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message)
	RunHeadless       func(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message)
	SetDashWrite      func(bool)
	SetDashToken      func(string)
	SetOpenBrowser    func(bool)
	SetAllowedHosts   func([]string)
	DashToken         string   // -dash-token value
	DashOpen          bool     // --open
	DashAllowedHosts  []string // --allowed-host
	ShutdownDashboard func()
}

// Run is the agent entry point. It preserves the exact behavior of the former
// func main(): resolve config, apply globals, register tools, start MCP, then
// dispatch to eval / one-shot / TUI / headless / REPL. Returns a process exit
// code (0 = normal). The cmd/ layer populates Options and calls this.
func Run(opts Options) int {
	urlFlag := &opts.URL
	modelFlag := &opts.Model
	resumeFlag := &opts.Resume
	promptFlag := &opts.Prompt
	yesFlag := &opts.Yes
	evalFlag := &opts.Eval
	forceEvalFlag := &opts.ForceEval
	runsFlag := &opts.Runs
	serveFlag := &opts.Serve
	serveWriteFlag := &opts.ServeWrite
	tuiFlag := &opts.Tui
	headlessFlag := &opts.Headless
	if opts.Prompt != "" {
		// One-shot mode reserves stdout for the final answer. The terminal
		// subscriber stays detached; a pipe-friendly subscriber writes
		// diagnostics to stderr without terminal wrapping.
		if opts.Output == nil {
			opts.Output = os.Stdout
		}
		if opts.ErrorOutput == nil {
			opts.ErrorOutput = os.Stderr
		}
		restoreStream := SetLiveStreamSuppressed(true)
		defer restoreStream()
		if opts.ExecQuiet {
			restoreSink := SetOutputSink(NewWriterOutputSink(io.Discard, false))
			defer restoreSink()
			unsub := bus.Subscribe(execEventSubscriber{w: opts.ErrorOutput, quiet: true})
			defer unsub()
		} else {
			restoreSink := SetOutputSink(NewWriterOutputSink(opts.ErrorOutput, false))
			defer restoreSink()
			unsub := bus.Subscribe(execEventSubscriber{w: opts.ErrorOutput})
			defer unsub()
		}
	} else {
		unsub := bus.Subscribe(stdoutSub) // terminal renders bus events; TUI/dashboard subscribe alongside
		defer unsub()
	}
	cfg, err := loadConfig()
	if err != nil {
		core.EmitError("config: " + err.Error())
		return 1
	}
	if *serveFlag != "" || *serveWriteFlag || *headlessFlag {
		if opts.SetDashWrite != nil {
			// WEB-9: browser submissions require an explicit --write or
			// headless mode. A TUI is an interactive terminal, but its
			// presence must not turn a read-only dashboard into a write
			// endpoint.
			opts.SetDashWrite(*serveWriteFlag || *headlessFlag)
		}
		if opts.SetDashToken != nil {
			opts.SetDashToken(opts.DashToken)
		}
		if opts.SetOpenBrowser != nil {
			opts.SetOpenBrowser(opts.DashOpen)
		}
		if opts.SetAllowedHosts != nil {
			opts.SetAllowedHosts(opts.DashAllowedHosts)
		}
		// Only headless has NO terminal, so only headless must route
		// approvals to the browser. In -serve-write REPL/TUI the user is at
		// the terminal, so approvals stay there (routing them to the browser
		// would be surprising). Headless sets web mode in runHeadless.
		addr := *serveFlag
		if addr == "" || addr == "on" || addr == "true" {
			// Default to loopback. A dashboard reachable from the LAN must be
			// an explicit choice ("-serve :7777" or "-serve 0.0.0.0:7777").
			addr = "127.0.0.1:7777"
		} else if !strings.Contains(addr, ":") {
			addr = ":" + addr // allow "-serve 7777"
		}
		if opts.StartDashboard != nil {
			if err := opts.StartDashboard(addr); err != nil {
				core.EmitError("dashboard: " + err.Error())
				if *headlessFlag {
					return 1
				}
				core.EmitStatus("dashboard: continuing without the web interface")
			}
		}
	}
	if cfg.CompactTokens > 0 {
		autoCompactTokens = cfg.CompactTokens
	}
	if cfg.CommandTimeoutSec > 0 {
		commandTimeout = time.Duration(cfg.CommandTimeoutSec) * time.Second
	}
	if cfg.MaxTokens > 0 {
		maxGenTokens = cfg.MaxTokens
	}
	if cfg.MaxTurnIters > 0 {
		maxTurnIters = cfg.MaxTurnIters
	}
	protectedPatterns = append(protectedPatterns, cfg.Protected...)
	// The default is distilled per-turn context. A nil pointer means the
	// config omitted the key; explicit false is the persistent opt-out.
	setRuntimeContextV2(cfg.ContextV2 == nil || *cfg.ContextV2)
	DefaultRuntime().SetBudgetConfig(cfg.BudgetMinutes, cfg.BudgetKTokens)
	setRuntimeVerifyCommand(cfg.VerifyCommand)
	assumeYes = *yesFlag
	forceEval = *forceEvalFlag
	if cfg.NotifySec != nil {
		notifySec = *cfg.NotifySec
	}
	setRuntimeCheckpointsOff(cfg.NoCheckpoints)
	DefaultRuntime().SetHooks(cfg.Hooks)
	if cfg.MaxFixAttempts > 0 {
		maxFixAttempts = cfg.MaxFixAttempts
	}
	if cfg.ChatRetryAttempts > 0 {
		chatRetryAttempts = cfg.ChatRetryAttempts
	}
	if cfg.CapNudgeLimit > 0 {
		capNudgeLimit = cfg.CapNudgeLimit
	}
	if cfg.ResumeTail > 0 {
		resumeTail = cfg.ResumeTail
	}
	if cfg.SubtaskMaxDepth > 0 {
		subtaskMaxDepth = cfg.SubtaskMaxDepth
	}
	if cfg.ContextV2Budget > 0 {
		distillBudget = cfg.ContextV2Budget
	}
	if cfg.ContextV2Window > 0 {
		contextV2Window = cfg.ContextV2Window
	}

	// Resolve base URL: explicit flag > config file > WSL2 gateway > localhost.
	baseURL := strings.TrimRight(*urlFlag, "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(cfg.URL, "/")
	}
	if baseURL == "" {
		host := "localhost"
		if isWSL() {
			if ip, err := windowsHostIP(); err == nil {
				host = ip
			}
		}
		baseURL = "http://" + host + ":1234"
	}

	// Clients document the base URL both with and without /v1. Accept both.
	baseURL = strings.TrimSuffix(baseURL, "/v1")

	// Resolve model: explicit flag > config file > first chat model on server.
	model := *modelFlag
	if model == "" {
		model = cfg.Model
	}
	// API key for authenticated endpoints: config "api_key", overridable by
	// COMPUTAH_API_KEY (env wins, matching the url/model precedence). Empty
	// for local servers — no auth header is sent. Resolve it BEFORE model
	// discovery: authenticated gateways also require auth on /v1/models.
	resolvedKey := cfg.APIKey
	if v := os.Getenv("COMPUTAH_API_KEY"); v != "" {
		resolvedKey = v
	}
	setRuntimeAPIKey(resolvedKey)

	// Validate the workdir before any network call. A scripted caller must
	// get an immediate, clear error rather than spend time on model discovery
	// for a directory that cannot be used.
	root, _ := os.Getwd()
	if opts.PositionalRoot != "" {
		abs, err := filepath.Abs(opts.PositionalRoot)
		if err != nil {
			core.EmitError("workdir: " + err.Error())
			return 1
		}
		root = abs
	}
	info, err := os.Stat(root)
	if err != nil {
		core.EmitError("workdir: " + core.LogSafe(root) + ": " + err.Error())
		return 1
	}
	if !info.IsDir() {
		core.EmitError("workdir: " + core.LogSafe(root) + " is not a directory")
		return 1
	}

	if model == "" {
		m, err := firstModel(baseURL)
		if err != nil {
			core.EmitError(fmt.Sprintf("can't reach %s or no usable model: %v", baseURL, err))
			core.EmitError("Is LM Studio's server running and reachable?")
			return 1
		}
		model = m
	}
	setRuntimeConnection(baseURL, model)
	setRuntimeModelConfig(cfg.PlanModel, cfg.FastModel, cfg.AuxModel)

	sb := &Sandbox{Root: root}
	if wd, err := os.Getwd(); err == nil {
		agentSourceDir = wd // where /reload rebuilds from
	}
	sessionStart = time.Now()           // session budget clock
	completerRoot, curRoot = root, root // completion and hooks resolve against the workdir
	DefaultRuntime().SetRoot(root)
	loadCustomCommands(root) // /<name> templates from .agent/commands/
	loadAgentRoles(root)     // spawn_task roles from .agent/agents/
	commandToolReadOnlyNames = append([]string(nil), cfg.ReadOnlyTools...)
	commandToolAutoApproveNames = append([]string(nil), cfg.AutoApproveTools...)
	priceInPerM, priceOutPerM = cfg.PriceInPerM, cfg.PriceOutPerM // cost estimation in /stats (0 = local/free, no cost shown)
	DefaultRuntime().SetPricing(cfg.PriceInPerM, cfg.PriceOutPerM)
	core.EmbedModel = cfg.EmbedModel // embedding model for code_search
	runToolRegistrations()           // decision/structured/embed tools, wired via cmd

	// External MCP tool servers from config: each one's tools join the
	// registry alongside the built-ins. Failures warn and continue — the
	// agent works without them.
	snapshotBuiltinToolsForRuntime(DefaultRuntime()) // record built-in names before MCP registration
	stopMCP := startMCPServersForRuntime(DefaultRuntime(), cfg.MCPServers)
	defer stopMCP()

	// Command tools load LAST so their shadow-check sees every built-in,
	// structured, embed, MCP tools already registered.
	loadCommandToolsForRuntime(DefaultRuntime(), root) // user tools from .agent/tools/*.json

	// Stdin ownership and Ctrl+C handling start before ANY mode runs: a -p
	// run without -yes still prompts y/N on mutating commands, and that
	// prompt reads from the lines channel — no reader, deadlock.
	interruptCh := interruptChan()
	signal.Notify(interruptCh, os.Interrupt)
	defer signal.Stop(interruptCh)
	initInput()

	// Non-interactive modes exit before the REPL. os.Exit skips defers, so
	// MCP children are stopped explicitly here.
	if *evalFlag != "" {
		code := runEval(root, *evalFlag, *runsFlag)
		stopMCP()
		return code
	}

	messages := []Message{{Role: "system", Content: buildSystemPrompt(root)}}
	if strings.Contains(messages[0].Content, "AGENTS.md ---") {
		core.EmitStatus("loaded AGENTS.md instructions")
	}

	st := newSessionStore(root)
	SetActiveSessionStore(st) // let the web dashboard browse sessions
	if *resumeFlag != "" {
		var path string
		var err error
		if *resumeFlag == "pick" {
			path, err = st.pickSession()
		} else {
			path, err = st.resolveSession(*resumeFlag)
		}
		if err != nil {
			core.EmitError("resume: " + core.LogSafe(err.Error()))
		} else if hist, herr := loadSession(path, resumeTail); herr != nil {
			core.EmitError("resume: " + core.LogSafe(herr.Error()))
		} else {
			messages = append(messages, hist...)
			core.EmitStatus(fmt.Sprintf("resumed %d messages from %s", len(hist), filepath.Base(path)))
			core.EmitStatus("(note: the first request reprocesses the resumed context — expect a slower first turn)")
		}
	}
	st.Append(messages) // new session file starts with system prompt (+ resumed tail)

	if *promptFlag != "" {
		code := runOneShot(sb, st, messages, *promptFlag, opts.ExecOutput, opts.ExecQuiet, opts.Output, opts.MaxTurns)
		stopMCP()
		return code
	}

	core.EmitStatus(fmt.Sprintf("computah · model=%s · server=%s · workdir=%s", model, baseURL, root))
	core.EmitStatus("Ctrl+C interrupts a turn · Ctrl+D quits · Ctrl+J adds a line · /help lists commands")
	if verifyCommand != "" {
		core.EmitStatus(fmt.Sprintf("verify: `%s` runs after any turn that modifies files", verifyCommand))
	}

	// -tui: run the full-screen interface instead of the REPL. It's a
	// separate event loop (bubbletea owns stdin), so it replaces — not
	// augments — the input loop below.
	if *tuiFlag {
		if opts.RunTUI != nil {
			opts.RunTUI(baseURL, model, sb, st, messages)
		}
		return 0
	}

	// -headless: no terminal interaction at all. The web dashboard is the
	// only interface — the agent blocks on browser submissions and runs
	// each as a turn, streaming all output through the bus (which the
	// dashboard renders over SSE). This is the clean web-only path: no TTY
	// reader, no select race, no TUI. Ctrl+C (SIGINT) still quits.
	if *headlessFlag {
		if opts.RunHeadless != nil {
			opts.RunHeadless(baseURL, model, sb, st, messages)
		}
		return 0
	}

	ctrl := NewSessionController(baseURL, model, sb, st, messages)
	SetActiveController(ctrl)
	defer SetActiveController(nil)
	messages = ctrl.Snapshot()
	inputCtx, stopInput := context.WithCancel(context.Background())
	defer stopInput()
	for {
		// Keep live session state on the input line instead of printing a
		// separate status line before every prompt. Non-TTY input keeps the
		// historical " > " prompt so scripted callers stay predictable.
		prompt := "> "
		if useTTY() {
			prompt = inputPrompt(model, messages, root)
		}
		// waitForInput owns the complete broker wait. A queued dashboard
		// prompt wakes an idle terminal read and is returned immediately;
		// typed input and terminal pastes use the same submission shape.
		submission, ok := waitForInput(inputCtx, prompt)
		if !ok {
			break
		}
		input := submission.Text
		if input == "" {
			// A bare Enter retries a failed turn when one is available.
			// Otherwise it is a no-op, as before.
			if submission.Source == InputFromKeyboard && ctrl.CanRetry() {
				result := ctrl.RetryLastTurn()
				messages = ctrl.Snapshot()
				emitTurnFailure(ctrl, result.Err)
			}
			continue
		}
		if submission.Source == InputFromBrowser {
			core.EmitStatusC(cDim, "  (from dashboard) "+input)
		}
		// Non-keyboard submissions are literal prompts. Their leading bytes
		// must never select shell, file, slash-command, or custom-command
		// behavior. This also applies to a deliberate multi-line paste.
		if submission.Source != InputFromKeyboard {
			result := ctrl.SubmitInput(input, submission.Source)
			messages = ctrl.Snapshot()
			if result.Err != nil && !errors.Is(result.Err, context.Canceled) {
				core.EmitError(result.Err.Error())
			}
			continue
		}
		// The shared dispatcher owns every command that does not require a
		// terminal outside the REPL. Terminal-only commands are identified by
		// capability and handled here.
		if strings.HasPrefix(input, "/") {
			name, _ := splitCommand(input)
			if ctrl.HandleCommandRequest(name, CapTerminal) {
				if result := ctrl.RunCommandCapability(ctrl.Interaction(), input, CapTerminal); result.Handled {
					messages = ctrl.Snapshot()
					emitTurnFailure(ctrl, result.Err)
					continue
				}
			}
		}
		if input == "/reload" {
			handleReload(baseURL, model, root)
			continue // only reached when the rebuild failed
		}
		// Unregistered slash commands are errors; custom commands are
		// registered in the same registry and dispatched above.
		if strings.HasPrefix(input, "/") {
			name, _, _ := strings.Cut(strings.TrimPrefix(input, "/"), " ")
			if _, isCustom := customCommands[name]; isCustom {
				core.EmitError(fmt.Sprintf("/%s requires arguments — usage: /%s <args>", core.LogSafe(name), core.LogSafe(name)))
				continue
			}
			if !isBuiltinCommand(name) {
				core.EmitError(fmt.Sprintf("unknown command /%s — /help lists commands", core.LogSafe(name)))
				continue
			}
		}
		result := ctrl.Submit(input)
		messages = ctrl.Snapshot()
		emitTurnFailure(ctrl, result.Err)
	}
	ctrl.Shutdown()
	sb.Summary()
	messages = ctrl.Snapshot()
	if st.HasTranscript() {
		st.generateTitle(messages) // one-line title for /resume pick (best-effort)
		core.EmitStatus("session saved: " + st.Path() + " — resume with: computah run --resume latest")
		if t := sessionTitle(st.Path()); t != "" {
			core.EmitStatus(fmt.Sprintf("titled: %q", t))
		}
	}
	return ctrl.ExitCode()
}

// inputPrompt places live session state on the input line. Keeping it in
// the prompt avoids a separate status line before every turn while still
// showing context pressure, model, and repository state.
func inputPrompt(model string, messages []Message, root string) string {
	return statusLine(model, messages, root) + " ❯ "
}

// emitTurnFailure shows a failed turn once and tells the user how to resume
// it. Frontends own this final presentation; lower layers return the error
// without also printing a duplicate.
func emitTurnFailure(ctrl *SessionController, err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrNoTurnToRetry) {
		return
	}
	core.EmitError("turn failed: " + err.Error())
	if ctrl.CanRetry() {
		core.EmitStatusC(cDim, "  press Enter to retry the saved turn, or type a new prompt")
	}
}

// statusLine composes the dim per-prompt status: model · context pressure ·
// project (branch, * when dirty). It's what turns "auto-compact surprised
// me" into "I watched the number climb".
func statusLine(model string, messages []Message, root string) string {
	used := estimateTokens(messages)
	s := fmt.Sprintf("%s · ~%dk/%dk · %s", model, used/1000, autoCompactTokens/1000, filepath.Base(root))
	run := func(args ...string) (string, bool) {
		r := ExecGitReadResult(root, args...)
		return strings.TrimSpace(r.Output), r.OK()
	}
	if branch, ok := run("rev-parse", "--abbrev-ref", "--short", "HEAD"); ok {
		dirty := ""
		if status, _ := run("status", "--porcelain"); status != "" {
			dirty = "*"
		}
		s += fmt.Sprintf(" (%s%s)", branch, dirty)
	}
	return truncateCells(s, max(1, core.TermWidth()-4))
}

// truncateCells limits a plain (unstyled) status line to the terminal width so
// a long model/branch name cannot overflow the prompt line. Callers must pass
// unstyled text; ANSI wrappers are applied afterward by the caller.
func truncateCells(s string, width int) string {
	if width <= 0 {
		return s
	}
	return ansi.Truncate(s, width, "…")
}

// expandFileRefs inlines @path references: "fix the bug in @cmd/add.go"
// appends that file's content to the message so the model doesn't spend a
// turn reading it. Only existing files under 64KB expand; anything else is
// left as literal text (an email address is not a file reference). Returns
// the expanded message and the paths that were attached.
func expandFileRefs(input, root string) (string, []string) {
	const maxAttach = 64 * 1024
	var attached []string
	var blocks strings.Builder
	for _, f := range strings.Fields(input) {
		if !strings.HasPrefix(f, "@") || len(f) < 2 {
			continue
		}
		ref := strings.TrimRight(f[1:], ".,;:!?)('\"") // strip trailing punctuation
		p := ref
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		if fi.Size() > maxAttach {
			fmt.Fprintf(&blocks, "\n\n--- @%s: too large to attach (%d bytes) — use read_file with offset/limit ---", ref, fi.Size())
			attached = append(attached, ref+" (too large)")
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fmt.Fprintf(&blocks, "\n\n--- content of @%s ---\n%s", ref, string(data))
		attached = append(attached, ref)
	}
	return input + blocks.String(), attached
}

// handleCopy pipes the last assistant reply to the Windows clipboard via
// clip.exe (WSL interop). Fails gracefully outside WSL.
func handleCopy(messages []Message) {
	var last string
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" && strings.TrimSpace(messages[i].Content) != "" {
			last = messages[i].Content
			break
		}
	}
	if last == "" {
		core.EmitStatus("nothing to copy yet")
		return
	}
	cmd := exec.Command("clip.exe")
	cmd.Stdin = strings.NewReader(last)
	if err := cmd.Run(); err != nil {
		core.EmitError("copy failed (clip.exe unavailable?): " + core.LogSafe(err.Error()))
		return
	}
	core.EmitStatus(fmt.Sprintf("copied last reply to the Windows clipboard (%d chars)", len(last)))
}

// handleReload implements /reload: rebuild the agent from its own source
// and re-exec into the new binary, resuming this session — the four-step
// install loop (quit, copy, rebuild, relaunch) as one command. The rebuild
// runs FIRST; a broken build leaves the current process running untouched.
func handleReload(baseURL, model, root string) {
	handleReloadWith(terminalInteractor{}, baseURL, model, root)
}

func handleReloadWith(_ Interactor, baseURL, model, root string) {
	srcDir := agentSourceDir
	if srcDir == "" {
		core.EmitError("reload: agent source directory unknown (started outside `go run`?)")
		return
	}
	core.EmitStatusC(cDim, "  (rebuilding agent from "+srcDir+")")
	// Build a real binary before replacing the current process. `go run` with
	// the old flag names cannot restart the Cobra CLI, and /dev/null is not a
	// usable output on Windows.
	tmp, err := os.CreateTemp("", "computah-reload-*")
	if err != nil {
		core.EmitError("reload: " + core.LogSafe(err.Error()))
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()
	out, code, err := ExecArgvContext(RuntimeContext(), srcDir, "go", "build", "-o", tmpPath, ".")
	if err != nil || code != 0 {
		core.EmitError("reload: build failed — staying on the current binary:")
		core.EmitError(tail(out, 2048))
		return
	}
	args := []string{tmpPath, "run", "--url", baseURL, "--model", model, "--resume", "latest", root}
	core.EmitStatus("reloading — resuming this session in the new build…")
	if err := execReplace(tmpPath, args, os.Environ()); err != nil {
		core.EmitError("reload: exec failed: " + core.LogSafe(err.Error()))
	}
}

// agentSourceDir is the directory the agent was launched from (captured at
// startup) — where /reload rebuilds.
var agentSourceDir string

// renderServerModels implements /models: which models the server has and —
// when the server is LM Studio — which are LOADED right now. LM Studio's
// native REST API (/api/v0/models) reports per-model state and context
// length; anything else falls back to the plain /v1/models list. Note on
// switching: LM Studio's JIT loading (on by default in server settings)
// means /model <id> works without touching the server — the first request
// after a switch loads the model and will be slow; whether the OLD model
// unloads is governed by the server's auto-unload/TTL settings, not by us.
func renderServerModels(baseURL, current string) string {
	type v0Model struct {
		ID        string `json:"id"`
		Type      string `json:"type"`
		State     string `json:"state"`
		MaxCtx    int    `json:"max_context_length"`
		Quant     string `json:"quantization"`
		Publisher string `json:"publisher"`
	}
	var out struct {
		Data []v0Model `json:"data"`
	}
	var b strings.Builder
	resp, err := httpClient.Get(baseURL + "/api/v0/models")
	if err == nil && resp.StatusCode == http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		if json.NewDecoder(resp.Body).Decode(&out) == nil && len(out.Data) > 0 {
			sort.Slice(out.Data, func(i, j int) bool { // loaded first
				return out.Data[i].State == "loaded" && out.Data[j].State != "loaded"
			})
			for _, m := range out.Data {
				marker := "  "
				if m.ID == current {
					marker = "* "
				}
				state := m.State
				if state == "" {
					state = "?"
				}
				extra := m.Quant
				if m.MaxCtx > 0 {
					extra += fmt.Sprintf(" · %dk ctx", m.MaxCtx/1000)
				}
				fmt.Fprintf(&b, "%s%-45s %-11s %-6s %s\n", marker, m.ID, "["+state+"]", m.Type, extra)
			}
			b.WriteString("switch with /model <id> — an unloaded model JIT-loads on its first request (slow first turn)")
			return b.String()
		}
		_ = resp.Body.Close()
	} else if resp != nil {
		_ = resp.Body.Close()
	}
	// Not LM Studio (or native API disabled): plain list, no state info.
	models, err := listModels(baseURL)
	if err != nil {
		return "models: " + core.LogSafe(err.Error())
	}
	for _, m := range models {
		marker := "  "
		if m == current {
			marker = "* "
		}
		b.WriteString(marker + m + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// handleDiff implements /diff [path]: what this session changed, per file —
// current content vs the pre-session backup (the same baseline /undo restores
// to). With no argument, every modified file; with one, just that file.
func handleDiff(sb *Sandbox, arg string) {
	paths := map[string]bool{}
	if arg != "" {
		p, err := sb.resolve(arg)
		if err != nil {
			core.EmitError("diff: " + core.LogSafe(err.Error()))
			return
		}
		paths[p] = true
	} else {
		for _, p := range sb.ModifiedFiles() {
			paths[p] = true
		}
		if len(paths) == 0 {
			core.EmitStatus("nothing modified this session")
			return
		}
	}
	for p := range paths {
		oldData, _, existed, err := sb.BackupData(p)
		if err != nil {
			core.EmitError(fmt.Sprintf("diff: %s: %v", core.LogSafe(p), err))
			continue
		}
		if !existed {
			oldData = nil
		}
		curData, err := os.ReadFile(p)
		if err != nil {
			core.EmitError(fmt.Sprintf("diff: %s: %v", core.LogSafe(p), err))
			continue
		}
		hunks := diffLines(string(oldData), string(curData))
		if len(hunks) == 0 {
			core.EmitStatus(fmt.Sprintf("%s: no changes vs session start", core.LogSafe(p)))
			continue
		}
		core.EmitStatusC(cCyan, "  "+core.LogSafe(p)+" (vs session start)")
		emitDiffPair(hunks, useColor, 400)
	}
}

// handleUndo implements /undo <path>: restore a file from this session's
// external backup. A file that this session created is removed.
func handleUndo(sb *Sandbox, arg string) {
	if arg == "" {
		if sb.ModifiedCount() == 0 {
			core.EmitStatus("nothing modified this session")
			return
		}
		core.EmitStatus("usage: /undo <path> — files modified this session:")
		for _, p := range sb.ModifiedFiles() {
			core.EmitStatus("  " + core.LogSafe(p))
		}
		return
	}
	path, err := sb.resolve(arg)
	if err != nil {
		core.EmitError("undo: " + core.LogSafe(err.Error()))
		return
	}
	_, _, existed, err := sb.BackupData(path)
	if err != nil {
		core.EmitError("undo: " + core.LogSafe(err.Error()))
		return
	}
	if !sb.ModifiedFile(path) {
		core.EmitError("undo: " + core.LogSafe(path) + " was not modified in this session")
		return
	}
	if err := sb.RestoreFromBackup(path); err != nil {
		core.EmitError("undo: " + core.LogSafe(err.Error()))
		return
	}
	if existed {
		core.EmitStatus(fmt.Sprintf("restored %s from this session's backup", core.LogSafe(path)))
	} else {
		core.EmitStatus(fmt.Sprintf("removed %s (created in this session)", core.LogSafe(path)))
	}
}

// handleAllow implements /allow: with no argument it lists the effective
// allowlist; with an entry it appends that rule; "revoke N" removes the
// numbered user rule. Exact rules are the default; append "*" for a prefix.
func handleAllow(arg string) {
	if arg == "" {
		core.EmitStatus("auto-approved (built-in prefixes):")
		for _, p := range autoApprovedPrefixes {
			core.EmitStatus("  " + core.LogSafe(p))
		}
		core.EmitStatus("auto-approved (built-in exact):")
		for _, e := range autoApprovedExact {
			core.EmitStatus("  " + e)
		}
		user := userAllowRules()
		if len(user) == 0 {
			core.EmitStatus(fmt.Sprintf("user rules: (none — add with /allow <exact command> or /allow <prefix>*, or edit %s)", allowFile()))
			return
		}
		core.EmitStatus(fmt.Sprintf("user rules (%s):", allowFile()))
		for i, rule := range user {
			core.EmitStatus(fmt.Sprintf("  %d. %s", i+1, core.LogSafe(rule.describe())))
		}
		core.EmitStatus("revoke with /allow revoke <number>")
		return
	}
	if strings.HasPrefix(arg, "revoke ") {
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(arg, "revoke ")))
		if err != nil || n < 1 {
			core.EmitError("usage: /allow revoke <rule number>")
			return
		}
		rule, msg := revokeAllowRule(n)
		if msg != "" {
			core.EmitError("error: " + msg)
			return
		}
		core.EmitStatus("revoked allow rule " + core.LogSafe(rule.describe()))
		return
	}
	rule, err := parseAllowRule(arg)
	if err != nil {
		core.EmitError("error: " + err.Error())
		return
	}
	if rule.Scope == "" {
		rule.Scope = canonicalScope(curRoot)
	}
	if msg := appendAllowRule(rule); msg != "" {
		core.EmitError("error: " + msg)
		return
	}
	core.EmitStatus("added allow rule " + core.LogSafe(rule.describe()) + " (effective immediately)")
}

// Tail returns the last n bytes of s (for showing the end of long output,
// where the actual error usually lives).
func Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...[truncated]\n" + s[len(s)-n:]
}
