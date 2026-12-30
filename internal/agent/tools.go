package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/policy"
)

// ---------- Tool registry ----------
//
// One source of truth per tool: its schema AND its handler live together in
// a Tool. registry() builds the list; toolSchemas() derives the API payload
// and Sandbox.Execute() dispatches by name — so the schema the model sees
// and the code that runs can never drift apart.

type Tool struct {
	Name     string
	Desc     string
	Props    map[string]any
	Required []string
	// RawSchema, when set, is used verbatim as the tool's JSON-schema
	// parameters (MCP servers ship their own); Props/Required are ignored.
	RawSchema map[string]any
	Handler   func(s *Sandbox, args toolArgs) string

	// owner identifies the MCP server that registered this tool. It is empty
	// for built-ins and command tools. Unexported so external registrars
	// cannot claim ownership of another provider's tools.
	owner string
}

// toolArgs wraps the decoded argument map with typed accessors.
type toolArgs map[string]any

// toolContextArgKey carries the controller-created turn context through a
// tool invocation. It is not a model argument and never appears in tool
// schemas. This key is removed before args leave the process.
const toolContextArgKey = "\x00computah_turn_context"

func withToolContext(args toolArgs, ctx context.Context) toolArgs {
	// Avoid a len(args)+1 capacity: a map can have at most max int entries,
	// so the increment can overflow and make the allocation size invalid.
	out := make(toolArgs)
	for k, v := range args {
		out[k] = v
	}
	out[toolContextArgKey] = ctx
	return out
}

func (a toolArgs) context() context.Context {
	if ctx, ok := a[toolContextArgKey].(context.Context); ok && ctx != nil {
		return ctx
	}
	return RuntimeContext()
}

// runtime returns the Runtime that owns the current tool call.
func (a toolArgs) runtime() *Runtime { return RuntimeFromContext(a.context()) }

// session returns the Session that owns the current tool call.
func (a toolArgs) session() *Session { return SessionFromContext(a.context()) }

// publicArgs removes internal dispatch metadata before arguments are sent to
// an external MCP server or command-tool process.
func (a toolArgs) public() map[string]any {
	out := make(map[string]any, len(a))
	for k, v := range a {
		if k != toolContextArgKey {
			out[k] = v
		}
	}
	return out
}

func (a toolArgs) str(key string) string {
	v, _ := a[key].(string)
	return v
}
func (a toolArgs) num(key string) int {
	if v, ok := a[key].(float64); ok {
		return int(v)
	}
	return 0
}

// registry is populated in tools.go-style init below; toolByName indexes it.
var registry []Tool
var toolByName = map[string]Tool{}

// registryMu protects the registry, its derived schema payload, and the
// read-only classification map. MCP supervision updates tools from a
// background goroutine while a turn builds requests and executes calls.
var registryMu sync.RWMutex

// defaultToolRegistry is the compatibility view of the package-level
// registry. New runtimes created with NewRuntime get isolated registries;
// the default runtime and legacy callers use this one.
// Its declaration lives in registry.go.

// replaceOwnedTools atomically replaces the tools owned by owner. MCP
// reconnects use this to remove stale tool names before publishing the
// server's current tools/list result. Built-ins and command tools have an
// empty owner and are never removed by this operation.
func replaceOwnedTools(owner string, ts []Tool, readOnly map[string]bool) []string {
	registryMu.Lock()
	defer registryMu.Unlock()
	removeOwnedLocked(owner)
	var skipped []string
	for _, t := range ts {
		if current, exists := toolByName[t.Name]; exists && current.owner != owner {
			// Never steal a name from a built-in, command tool, or another
			// MCP server. The owner can reclaim it if that provider releases
			// it before the next tools/list refresh.
			skipped = append(skipped, t.Name)
			continue
		}
		t.owner = owner
		registerLocked(t)
		if readOnly[t.Name] {
			readOnlyTools[t.Name] = true
		} else {
			delete(readOnlyTools, t.Name)
		}
	}
	buildToolSchemasLocked()
	return skipped
}

// unregisterOwnedTools removes only the names still owned by owner. A tool
// name reused by another MCP server must survive this cleanup.
func unregisterOwnedTools(owner string, names ...string) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if len(names) == 0 {
		removeOwnedLocked(owner)
	} else {
		removeOwnedNamesLocked(owner, names)
	}
	buildToolSchemasLocked()
}

func removeOwnedLocked(owner string) {
	kept := registry[:0]
	for _, t := range registry {
		if t.owner == owner {
			deleteOwnedIndexLocked(owner, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	registry = kept
}

func removeOwnedNamesLocked(owner string, names []string) {
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
	}
	kept := registry[:0]
	for _, t := range registry {
		if t.owner == owner && drop[t.Name] {
			deleteOwnedIndexLocked(owner, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	registry = kept
}

// deleteOwnedIndexLocked deletes the name index only when it still points to
// a tool owned by owner. A same-name tool registered by another provider must
// survive this server's cleanup.
func deleteOwnedIndexLocked(owner, name string) {
	t, ok := toolByName[name]
	if !ok || t.owner != owner {
		return
	}
	delete(toolByName, name)
	delete(readOnlyTools, name)
}

func registerLocked(t Tool) {
	if _, exists := toolByName[t.Name]; !exists {
		registry = append(registry, t)
	} else {
		// Replace in place so re-registration (tests, re-init) updates
		// rather than duplicating — a duplicate would list twice in
		// /tools and bloat the schema payload.
		for i := range registry {
			if registry[i].Name == t.Name {
				registry[i] = t
				break
			}
		}
	}
	toolByName[t.Name] = t
}

func registerTools(ts ...Tool) {
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, t := range ts {
		// Built-ins and command tools are unowned. Preserve the caller's
		// owner only through the owner-scoped MCP replacement APIs.
		t.owner = ""
		registerLocked(t)
	}
}

// unregisterTools removes tools by name from the registry and index — used
// to suppress redundant tools (e.g. when an MCP server supersedes a
// built-in tool). buildToolSchemas must be called after.
func unregisterTools(names ...string) {
	registryMu.Lock()
	defer registryMu.Unlock()
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
		delete(toolByName, n)
		delete(readOnlyTools, n)
	}
	kept := registry[:0]
	for _, t := range registry {
		if !drop[t.Name] {
			kept = append(kept, t)
		}
	}
	registry = kept
}

func lookupRegisteredTool(name string) (Tool, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	t, ok := toolByName[name]
	return t, ok
}

// canClaimToolName reports whether owner may register name without
// displacing a built-in, command tool, or another MCP server. Existing tools
// owned by the same server are replaceable across reconnects.
func canClaimToolName(owner, name string) bool {
	registryMu.RLock()
	defer registryMu.RUnlock()
	t, ok := toolByName[name]
	return !ok || t.owner == owner
}

// registeredTools returns a point-in-time copy of the registry for display
// and tests. The copy is safe after the lock is released; handlers and schema
// maps are immutable once published.
func registeredTools() []Tool {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]Tool, len(registry))
	copy(out, registry)
	return out
}

func toolIsReadOnly(name string) bool {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return readOnlyTools[name]
}

func setToolReadOnly(name string, readOnly bool) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if readOnly {
		readOnlyTools[name] = true
	} else {
		delete(readOnlyTools, name)
	}
}

var tools []map[string]any

func buildToolSchemas() {
	registryMu.Lock()
	defer registryMu.Unlock()
	buildToolSchemasLocked()
}

func buildToolSchemasLocked() {
	tools = tools[:0]
	for _, t := range registry {
		if t.RawSchema != nil {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Desc,
					"parameters":  sanitizeSchema(t.RawSchema),
				},
			})
			continue
		}
		tools = append(tools, toolDef(t.Name, t.Desc, t.Props, t.Required))
	}
}

// sanitizeSchema normalizes a JSON Schema object for strict server-side
// validators (LM Studio rejects tools/list payloads where required is null
// rather than an array, or properties is absent). MCP servers and the SDK
// legitimately omit these, so we fill them in: an object schema always gets
// a properties object and a required array. Returns a shallow copy so the
// source schema is untouched.
func sanitizeSchema(s map[string]any) map[string]any {
	// Bound the input size before using it as a capacity hint. We intentionally
	// avoid arithmetic on n (for example n+2) so size computation cannot
	// overflow in allocation-related expressions.
	const maxSchemaKeys = 1 << 20
	var out map[string]any
	if n := len(s); n <= maxSchemaKeys {
		out = make(map[string]any, n)
	} else {
		out = make(map[string]any)
	}
	for k, v := range s {
		out[k] = v
	}
	if out["type"] == nil {
		out["type"] = "object"
	}
	if out["type"] == "object" {
		if _, ok := out["properties"].(map[string]any); !ok {
			out["properties"] = map[string]any{}
		}
		// required must be an array — never null/absent for strict validators.
		switch out["required"].(type) {
		case []any, []string:
			// already an array; leave it
		default:
			out["required"] = []string{}
		}
	}
	return out
}

func init() {
	registerTools(
		Tool{
			Name: "read_file",
			Desc: "Read a text file. Relative paths resolve against the working directory; absolute paths are allowed. For very large files, use offset/limit to read a window.",
			Props: map[string]any{
				"path":   map[string]any{"type": "string", "description": "Path to the file"},
				"offset": map[string]any{"type": "integer", "description": "1-based line to start from (optional)"},
				"limit":  map[string]any{"type": "integer", "description": "Max lines to return (optional)"},
			},
			Required: []string{"path"},
			Handler:  (*Sandbox).toolReadFile,
		},
		Tool{
			Name: "write_file",
			Desc: "Create a new file, or fully overwrite an existing one. Parent directories are created automatically. Content must be the complete, final file. For changing part of an existing file, prefer edit_file. When overwriting, the result includes a diff against the previous content — read it and confirm the change matches your intent.",
			Props: map[string]any{
				"path":    map[string]any{"type": "string", "description": "Path to the file (not a directory)"},
				"content": map[string]any{"type": "string", "description": "Full, real file content to write"},
			},
			Required: []string{"path", "content"},
			Handler:  (*Sandbox).toolWriteFile,
		},
		Tool{
			Name: "edit_file",
			Desc: "Replace old_str with new_str in a file. By default old_str must appear exactly once (matching whitespace exactly). Set replace_all=true to replace every occurrence. Preferred over write_file for modifying existing files. The result includes a diff of the change — read it and confirm it matches your intent before moving on; if it does not, correct it immediately.",
			Props: map[string]any{
				"path":        map[string]any{"type": "string", "description": "Path to the file to edit"},
				"old_str":     map[string]any{"type": "string", "description": "Exact existing text to replace"},
				"new_str":     map[string]any{"type": "string", "description": "Replacement text (empty string deletes old_str)"},
				"replace_all": map[string]any{"type": "boolean", "description": "Replace every occurrence instead of requiring uniqueness (optional, default false)"},
			},
			Required: []string{"path", "old_str", "new_str"},
			Handler:  (*Sandbox).toolEditFile,
		},
		Tool{
			Name: "list_dir",
			Desc: "List files and subdirectories at a path. Use \".\" for the working directory.",
			Props: map[string]any{
				"path": map[string]any{"type": "string", "description": "Directory path, \".\" for the working directory"},
			},
			Required: []string{"path"},
			Handler:  (*Sandbox).toolListDir,
		},
		Tool{
			Name: "search_files",
			Desc: "Search file contents with a regular expression, like grep -rn. Returns matching lines as path:line: text. Skips .git, node_modules, and binary files.",
			Props: map[string]any{
				"pattern": map[string]any{"type": "string", "description": "Go/RE2 regular expression to search for"},
				"path":    map[string]any{"type": "string", "description": "Directory to search (default: the working directory)"},
			},
			Required: []string{"pattern"},
			Handler:  (*Sandbox).toolSearchFiles,
		},
		Tool{
			Name: "tree",
			Desc: "Show a recursive directory tree from a path, depth-limited. Use this once to orient in a project instead of many list_dir calls. Skips .git, node_modules, and other noise.",
			Props: map[string]any{
				"path":  map[string]any{"type": "string", "description": "Root directory (default: the working directory)"},
				"depth": map[string]any{"type": "integer", "description": "Max depth to descend (default 3)"},
			},
			Required: []string{},
			Handler:  (*Sandbox).toolTree,
		},
		Tool{
			Name: "fetch_url",
			Desc: "Fetch the text content of an http(s) URL (documentation, API responses, raw source). HTML is returned as-is. The user approves each fetch. Use for looking up references the user points you to or that a task requires.",
			Props: map[string]any{
				"url": map[string]any{"type": "string", "description": "The http(s) URL to fetch"},
			},
			Required: []string{"url"},
			Handler:  (*Sandbox).toolFetchURL,
		},
		Tool{
			Name: "glob",
			Desc: "Find files by name pattern (like 'find -name'), recursively from a path. Pattern matches base names: '*.sql', 'main.*', 'Dockerfile'. Use this to locate files by name; use search_files to search file CONTENTS.",
			Props: map[string]any{
				"pattern": map[string]any{"type": "string", "description": "Filename glob, e.g. '*.sql'"},
				"path":    map[string]any{"type": "string", "description": "Directory to search from (default: the working directory)"},
			},
			Required: []string{"pattern"},
			Handler:  (*Sandbox).toolGlob,
		},
		Tool{
			Name: "spawn_task",
			Desc: "Delegate a self-contained subtask to a fresh agent context with the same tools. Use for big multi-part work: each part runs without the parent's accumulated context, and only the final summary returns. Give a complete, standalone task description — the subtask cannot see this conversation. Optionally name a role (a defined specialist with its own instructions, possibly its own model).",
			Props: map[string]any{
				"task": map[string]any{"type": "string", "description": "Complete standalone description of the subtask, including any paths or requirements it needs"},
				"role": map[string]any{"type": "string", "description": "Optional named agent role from .agent/agents/ (ask the user, or omit for a plain subtask)"},
			},
			Required: []string{"task"},
			Handler:  toolSpawnTask,
		},
		Tool{
			Name: "update_todos",
			Desc: "Maintain a visible task checklist for multi-step work. Call it when starting a task with 3+ steps (all items pending), and again as each step completes (same list, done flags updated). The user sees the checklist in their terminal — keep item text short. Replaces the whole list each call.",
			Props: map[string]any{
				"todos": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"text": map[string]any{"type": "string", "description": "Short imperative step description"},
							"done": map[string]any{"type": "boolean", "description": "true once the step is complete"},
						},
						"required": []string{"text"},
					},
					"description": "The complete current checklist, in order",
				},
			},
			Required: []string{"todos"},
			Handler:  (*Sandbox).toolUpdateTodos,
		},
		Tool{
			Name: "run_command",
			Desc: "Propose a shell command to run in the working directory. Available: build/test tools, git, gh (GitHub CLI), and code (opens files/folders in VS Code). Read-only commands (git status/diff/log/show, gh pr list/view, code) run immediately; anything mutating (git add/commit/push, gh pr create, builds, deletions) asks the user to approve first. Output (stdout+stderr) and the exit code are returned.",
			Props: map[string]any{
				"command": map[string]any{"type": "string", "description": "The shell command to run"},
			},
			Required: []string{"command"},
			Handler:  (*Sandbox).toolRunCommand,
		},
	)
	buildToolSchemas()
}

// ---------- Command auto-approval ----------

// Read-only commands that run without the y/N prompt. Everything that
// mutates state — git add/commit/push, gh pr create, builds, deletions —
// still requires explicit user approval.
var autoApprovedPrefixes = []string{
	"git status", "git diff", "git log", "git show", "git ls-files",
	"git blame", "git stash list",
	"gh pr list", "gh pr view", "gh pr status", "gh issue list",
	"gh issue view", "gh repo view", "gh run list", "gh run view",
	// "code" is handled specially in autoApproved: allowed only without flags,
	// so "code ." opens silently but "code --install-extension x" prompts.
	// plain read-only shell commands (space-suffixed so "ls" can't match "lsblk")
	"ls ", "cat ", "head ", "tail ", "wc ", "stat ", "file ", "tree ",
	"which ", "grep ", "du ", "df ",
}

var autoApprovedExact = []string{
	"git branch", "git remote -v", "code",
	"ls", "pwd", "tree", "df", "du",
}

// autoApproved reports whether cmd may run without confirmation. Any shell
// chaining or substitution disqualifies it — "git status && rm -rf /" must
// not ride the allowlist.
// autoApproved reports whether a command runs without the y/N prompt: the
// BUILT-IN read-only rules, or the user's personal allowlist. The two are
// deliberately separate functions because they mean different things —
// built-in approval means "side-effect-free"; user approval means only "the
// user is tired of confirming this". The repeat-breaker's idempotence check
// must use builtinAutoApproved: a user who allowlisted "go " has approved
// "go run . migrate" for CONVENIENCE, not declared it free of side effects.
func autoApproved(cmd string) bool {
	return autoApprovedIn(cmd, curRoot)
}

// autoApprovedIn reports whether cmd runs without a prompt in dir. Built-in
// read-only rules are not directory-scoped. User rules are exact by default;
// a rule written with a trailing "*" authorizes only the stated prefix.
func autoApprovedIn(cmd, dir string) bool {
	if builtinAutoApprovedIn(cmd, dir) {
		return true
	}
	_, ok := userAllowAutoApproveIn(cmd, dir)
	return ok
}

// builtinAutoApprovedIn adds the workspace path policy to the built-in
// read-only rules. Silent reads must not reach outside the workspace or a
// protected file. A command that fails this check still prompts normally.
func builtinAutoApprovedIn(cmd, dir string) bool {
	if !builtinAutoApproved(cmd) {
		return false
	}
	return autoReadPathsSafe(cmd, dir)
}

// autoReadPathsSafe validates path-like arguments for commands that are
// silent only because they read. Options that take a file are checked both
// in --opt=value form and as the following token. Ambiguous tokens fail
// closed to a prompt rather than silently reading outside the workspace.
func autoReadPathsSafe(command, root string) bool {
	for _, segment := range strings.Split(command, "&&") {
		words, ok := policy.SplitShellWords(strings.TrimSpace(segment))
		if !ok || len(words) == 0 {
			return false
		}
		switch words[0] {
		case "cat", "cut", "df", "du", "file", "head", "ls",
			"stat", "tail", "tree", "wc":
		case "grep", "rg":
			// The first bare argument is the pattern. Remaining bare arguments
			// are paths and must still pass the workspace check.
		default:
			continue
		}
		patternSeen := false
		for _, arg := range words[1:] {
			candidate := arg
			if strings.HasPrefix(arg, "-") {
				// Option flags are not paths. For --name=value, check the
				// value too: it may be a file, directory, or other payload.
				_, value, found := strings.Cut(arg, "=")
				if !found || value == "" {
					continue
				}
				candidate = value
			}
			if candidate == "" {
				continue
			}
			if (words[0] == "grep" || words[0] == "rg") && !patternSeen {
				patternSeen = true
				if !looksLikePathArg(candidate) {
					continue
				}
			}
			if !autoReadPathAllowed(root, candidate) {
				return false
			}
		}
	}
	return true
}

func looksLikePathArg(s string) bool {
	return s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "~/") || strings.ContainsRune(s, '/') || strings.ContainsRune(s, '\\')
}

func autoReadPathAllowed(root, candidate string) bool {
	if candidate == "~" || strings.HasPrefix(candidate, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		candidate = filepath.Join(home, strings.TrimPrefix(candidate, "~"))
	}
	path := candidate
	if !filepath.IsAbs(path) {
		// Windows does not report "/c/x", "\x", or "C:x" as absolute, but the
		// shell can resolve them outside the workspace. Do not join them.
		if filepath.VolumeName(path) != "" || strings.HasPrefix(filepath.ToSlash(path), "/") {
			return false
		}
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if isProtected(path) {
		return false
	}
	// Resolve symlinks as well as textual traversal. A link inside the
	// workspace must not turn a silent read into an outside read.
	_, err = core.ConfinePath(root, path)
	return err == nil
}

// builtinAutoApproved is the read-only ruleset only — no user allowlist.
func builtinAutoApproved(cmd string) bool {
	// Absolute disqualifiers: substitution, expansion, and redirection are
	// never safe to auto-approve. A genuinely read-only command needs none of
	// these — if present, fall through to the y/N prompt so a human sees it.
	// "$" catches all shell expansion ($IFS, $9, ${var}, $(...)), the classic
	// space/content-substitution bypasses; "(" catches subshells and process
	// substitution. Presence means "prompt", not "block" — the command can
	// still run, it just won't run silently.
	if strings.ContainsAny(cmd, ";|`<>\n$(") {
		return false
	}
	// A && chain is approved only if EVERY segment is approved on its own —
	// "git status && rm -rf /" fails on the second segment. Chain segments
	// go through autoApproved (not builtin) so user prefixes still count for
	// PROMPTING purposes; idempotence callers never see chains approved this
	// way because the top-level builtin check re-evaluates the whole string.
	if strings.Contains(cmd, "&&") {
		for _, part := range strings.Split(cmd, "&&") {
			part = strings.TrimSpace(part)
			if part == "" || !builtinAutoApproved(part) {
				return false
			}
		}
		return true
	}
	if strings.Contains(cmd, "&") {
		return false // bare backgrounding is not auto-approvable
	}
	for _, e := range autoApprovedExact {
		if cmd == e {
			return true
		}
	}
	// "code" opens files/folders in VS Code — auto-approve only when no
	// argument is a flag, so "code ." runs silently but --install-extension,
	// --command, etc. still prompt. A user allowlist entry can override.
	if strings.HasPrefix(cmd, "code ") {
		flagged := false
		for _, f := range strings.Fields(cmd)[1:] {
			if strings.HasPrefix(f, "-") {
				flagged = true
				break
			}
		}
		if !flagged {
			return true
		}
	}
	for _, p := range autoApprovedPrefixes {
		if strings.HasPrefix(p, "git ") {
			continue // git uses the option-aware check below
		}
		if cmd == p || strings.HasPrefix(cmd, p) {
			// "file" and "tree" accept options that write output or
			// compile data. Revalidate the complete candidate.
			first := strings.Fields(cmd)[0]
			if first == "file" || first == "tree" {
				return safeReadOnlyCommand(cmd)
			}
			return true
		}
	}
	// git is checked separately: a plain prefix match would make a write
	// option such as "git diff --output=file" auto-approved.
	return gitAutoApproved(cmd)
}

// gitAutoApproved validates auto-approved git invocations by subcommand and
// option. Prefix matching alone would accept "git difftool" as "git diff" and,
// worse, allow the diff write-option "git diff --output=<file>". Options after
// "--" are paths, so they do not affect this check.
func gitAutoApproved(cmd string) bool {
	_, ok := parseGitReadArgv(cmd)
	return ok
}

// ---------- Hooks ----------
//
// User-defined shell commands at lifecycle points — how invariants get
// enforced WITHOUT spending model turns on them: gofmt after every edit,
// a lint gate before every command, a status refresh after every turn.
//
//	"hooks": {
//	  "post_edit":   "gofmt -w \"$COMPUTAH_HOOK_FILE\"", // after write_file/edit_file
//	  "pre_command": "true",                              // before run_command; nonzero exit BLOCKS the command
//	  "post_turn":   "git status -sb"                     // after every completed turn
//	}
//
// Hook values are passed through environment variables. Hook commands must
// reference "$COMPUTAH_HOOK_FILE" and "$COMPUTAH_HOOK_CMD" with shell quotes.
var hooks map[string]string

// curRoot is the working directory (set in main); hooks resolve against it.
var curRoot = "."

// ---------- Protected paths ----------
//
// Protected path policy lives in internal/policy. The compatibility wrappers
// and legacy storage are in policy_compat.go.

// runHook executes a configured hook. Returns the output and whether it
// succeeded; (_, true) when no such hook is configured. Values are delivered
// through environment variables so shell metacharacters in file paths or
// commands remain data when the hook references the variable with quotes.
func runHook(name string, values map[string]string) (string, bool) {
	cmdStr, ok := hooks[name]
	if !ok || strings.TrimSpace(cmdStr) == "" {
		return "", true
	}
	return runHookWithEnv(cmdStr, values)
}

// runHookContext executes a configured hook under the active turn context.
func runHookContext(ctx context.Context, name string, values map[string]string) (string, bool) {
	cmdStr, ok := hooks[name]
	if !ok || strings.TrimSpace(cmdStr) == "" {
		return "", true
	}
	return runHookWithEnvContext(ctx, cmdStr, values)
}

// runHookContextForRuntime executes a runtime-configured hook under the
// active turn context.
func runHookContextForRuntime(ctx context.Context, rt *Runtime, name string, values map[string]string) (string, bool) {
	if rt == nil {
		rt = DefaultRuntime()
	}
	hooks := rt.Hooks()
	cmdStr, ok := hooks[name]
	if !ok || strings.TrimSpace(cmdStr) == "" {
		return "", true
	}
	return runHookWithEnvContext(ctx, cmdStr, values)
}

func commandEnvironment() []string {
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "COMPUTAH_API_KEY", "COMPUTAH_DASH_TOKEN":
			continue
		}
		env = append(env, entry)
	}
	return env
}

func runHookWithEnv(cmdStr string, values map[string]string) (string, bool) {
	return runHookWithEnvContext(RuntimeContext(), cmdStr, values)
}

func runHookWithEnvContext(ctx context.Context, cmdStr string, values map[string]string) (string, bool) {
	env := commandEnvironment()
	for key, value := range values {
		envName := "COMPUTAH_HOOK_" + strings.ToUpper(key)
		env = append(env, envName+"="+value)
	}
	cmdCtx, cancel := operationContextFrom(ctx, commandTimeout)
	defer cancel()
	if err := core.VetCommand(cmdStr); err != nil {
		return err.Error(), false
	}
	shell, shellArgs := shellCommand(cmdStr)
	cmd := exec.CommandContext(cmdCtx, shell, shellArgs...)
	cmd.Dir = curRoot
	cmd.Env = env
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if cmdCtx.Err() == context.DeadlineExceeded {
		return string(out) + "\nhook timed out", false
	}
	if cmdCtx.Err() != nil {
		return string(out) + "\nhook canceled", false
	}
	if err != nil {
		return string(out), false
	}
	return string(out), true
}

// ---------- Visible todo tracking ----------
//
// The model maintains a checklist via update_todos; the harness renders it
// as ☐/☑ in the trace so a long multi-step turn shows WHERE it is, and the
// model keeps itself on rails. Session-scoped; /todos reprints it.

type todoItem struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

var todosState struct {
	sync.RWMutex
	items []todoItem
}

func setTodos(items []todoItem) {
	todosState.Lock()
	todosState.items = append([]todoItem(nil), items...)
	todosState.Unlock()
	core.EmitState(CurrentDashboardState())
}

// setTodosForSession updates the todo list owned by one session.
func setTodosForSession(s *Session, items []todoItem) {
	if s == nil {
		s = compatSession
	}
	s.setTodos(items)
}

func currentTodosForSession(s *Session) []todoItem {
	if s == nil {
		s = compatSession
	}
	return s.currentTodos()
}

func currentTodos() []todoItem {
	todosState.RLock()
	defer todosState.RUnlock()
	out := make([]todoItem, len(todosState.items))
	copy(out, todosState.items)
	return out
}

func (s *Sandbox) toolUpdateTodos(a toolArgs) string {
	raw, err := json.Marshal(a["todos"])
	if err != nil {
		return "ERROR: bad todos payload"
	}
	var items []todoItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return "ERROR: todos must be an array of {text, done}"
	}
	session := a.session()
	if len(items) == 0 {
		setTodosForSession(session, nil)
		return "OK: todo list cleared"
	}
	if len(items) > 20 {
		return "ERROR: keep the checklist to 20 items or fewer — group steps"
	}
	setTodosForSession(session, items)
	renderTodosForSession(session)
	done := 0
	for _, t := range items {
		if t.Done {
			done++
		}
	}
	return fmt.Sprintf("OK: checklist updated — %d/%d done", done, len(items))
}

func renderTodosForSession(s *Session) {
	emitLine(renderTodoLinesForSession(s))
}

func renderTodoLinesForSession(s *Session) string {
	var b strings.Builder
	for _, t := range currentTodosForSession(s) {
		if t.Done {
			b.WriteString("    ☑ " + t.Text + "\n")
		} else {
			b.WriteString("    ☐ " + t.Text + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// ---------- Tool execution ----------

// commandTimeout caps a single run_command execution. Overridable via
// command_timeout_sec in ~/.agent/config.json (applied in main) — bump it
// for projects whose full test suite or build legitimately runs long.
var commandTimeout = 5 * time.Minute

type Sandbox struct {
	Root     string
	modified mutationState // canonical paths of every file written this session

	backupStore *SessionStore // session namespace for external backups
	backupID    string
	backupMu    sync.Mutex

	// writeFile is the low-level write primitive used by mutation
	// transactions. Tests may replace it to simulate a mid-batch failure.
	writeFile func(path string, data []byte, mode os.FileMode) error
}

func (s *Sandbox) mutationWriter() func(string, []byte, os.FileMode) error {
	if s.writeFile != nil {
		return s.writeFile
	}
	return mutationWrite
}

func (s *Sandbox) resolve(p string) (string, error) {
	if p == "" {
		p = "."
	}
	// Confine to the sandbox root: the agent operates only within its working
	// directory, so paths that escape it (via "..", or an absolute path
	// elsewhere) are rejected. This is the single chokepoint for all
	// model-driven file access.
	return core.ConfinePath(s.Root, p)
}

// backup snapshots the pre-session content in the session's external backup
// store. The backup is created once per canonical path, and symlinks are
// rejected. Backups never appear in the repository.
func (s *Sandbox) backup(path string) (bool, error) {
	return s.backupCanonical(path)
}

// backupStoreForSession resolves the store for this sandbox. SessionStore
// supplies the session identity; tests that use a bare Sandbox get a private
// namespace.
func (s *Sandbox) backupStoreForSession() (*backupIndex, error) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	session := s.backupID
	if s.backupStore != nil {
		session = s.backupStore.BackupSessionID()
	}
	if session == "" {
		session = newBackupSessionID()
		s.backupID = session
	}
	return backupStoreFor(s.Root, session)
}

// SetBackupStore attaches the session-scoped backup namespace.
func (s *Sandbox) SetBackupStore(st *SessionStore) {
	s.backupMu.Lock()
	s.backupStore = st
	s.backupID = ""
	s.backupMu.Unlock()
}

// backupDestination returns the display path for a backup.
func (s *Sandbox) backupDestination(path string) string {
	idx, err := s.backupStoreForSession()
	if err != nil {
		return "the session backup store"
	}
	if backup, ok := idx.pathFor(path); ok {
		return idx.displayPath(backup)
	}
	return "the session backup store"
}

// Execute dispatches a tool call by name through the registry. A panic in a
// handler is converted to an ERROR result instead of killing the process —
// the model sees the failure and the session (and its context) survives.
func (s *Sandbox) Execute(name string, args map[string]any) string {
	return s.execute(name, args, true, turnPolicy{})
}

// execute runs one tool. When announce is false, the caller owns result-event
// emission; the turn loop uses this to keep parallel read-only result lines in
// model call order. The policy is request-scoped, so a plan turn cannot leak
// its read-only restriction into a concurrent normal turn.
// The defer also covers errors and recovered panics.
func (s *Sandbox) execute(name string, args map[string]any, announce bool, policy turnPolicy) (result string) {
	return s.executeContext(RuntimeContext(), name, args, announce, policy)
}

func (s *Sandbox) executeContext(ctx context.Context, name string, args map[string]any, announce bool, policy turnPolicy) (result string) {
	rt := RuntimeFromContext(ctx)
	session := SessionFromContext(ctx)
	ctx = withSessionContext(ctx, rt, session)
	defer func() {
		if r := recover(); r != nil {
			result = fmt.Sprintf("ERROR: tool %s panicked: %v", name, r)
			emitLineC(cRed, "  ✗ "+result)
		}
		if announce {
			emitToolResultSummary(name, result)
		}
	}()
	t, ok := rt.ToolRegistry().lookup(name)
	if !ok {
		return "ERROR: unknown tool " + name
	}
	if policy.plan && !rt.ToolRegistry().isReadOnly(name) && name != "update_todos" {
		emitLineC(cYellow, "  ✗ blocked (plan mode): "+core.LogSafe(name))
		return "ERROR: plan mode is read-only — no modifications until the user approves the plan. Include this step in the plan instead."
	}
	if refusal := validateRequiredToolArgs(t, args); refusal != "" {
		return refusal
	}
	result = t.Handler(s, withToolContext(toolArgs(args), ctx))
	return capToolResult(result)
}

// capToolResult bounds every tool result in one place. Individual tools may
// use a smaller limit, but no MCP or built-in result can flood the context.
func capToolResult(s string) string {
	const limit = 100 * 1024
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "\n...[tool result truncated at 100KB]"
}

func decodeToolArguments(name, raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("ERROR: %s arguments are not valid JSON: empty arguments. Re-send the tool call with a complete JSON object", name)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
		return nil, fmt.Errorf("ERROR: %s arguments are not valid JSON: %v. Re-send the tool call with a complete JSON object", name, err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

func validateRequiredToolArgs(t Tool, args map[string]any) string {
	for _, name := range t.Required {
		if _, ok := args[name]; !ok {
			return "ERROR: " + t.Name + " missing required argument " + strconv.Quote(name) + " (requires parameter)"
		}
	}
	if t.RawSchema != nil {
		required, _ := t.RawSchema["required"].([]string)
		if required == nil {
			if vals, ok := t.RawSchema["required"].([]any); ok {
				for _, v := range vals {
					if s, ok := v.(string); ok {
						required = append(required, s)
					}
				}
			}
		}
		for _, name := range required {
			if _, ok := args[name]; !ok {
				return "ERROR: " + t.Name + " missing required argument " + strconv.Quote(name) + " (requires parameter)"
			}
		}
	}
	return ""
}
func emitToolResultSummary(name, result string) {
	if summary := summarizeToolResult(name, result); summary != "" {
		emitToolDone(name, summary)
	}
}

func (s *Sandbox) toolReadFile(a toolArgs) string {
	path, err := s.resolve(a.str("path"))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	content := string(data)
	// Optional line window for huge files.
	if offset, limit := a.num("offset"), a.num("limit"); offset > 0 || limit > 0 {
		lines := strings.Split(content, "\n")
		start := 0
		if offset > 0 {
			start = offset - 1
		}
		if start >= len(lines) {
			return fmt.Sprintf("ERROR: offset %d beyond end of file (%d lines)", offset, len(lines))
		}
		end := len(lines)
		if limit > 0 && start+limit < end {
			end = start + limit
		}
		return fmt.Sprintf("(lines %d-%d of %d)\n%s", start+1, end, len(lines),
			strings.Join(lines[start:end], "\n"))
	}
	// Generous limit — with a 262k-context model, big files are fine;
	// this only guards against accidentally reading something enormous.
	const limit = 256 * 1024
	if len(content) > limit {
		return content[:limit] + "\n...[truncated at 256KB — use offset/limit to read further]"
	}
	return content
}

func (s *Sandbox) toolWriteFile(a toolArgs) string {
	rel := a.str("path")
	if isProtected(rel) {
		emitLineC(cRed, "  ✗ REJECTED write to "+core.LogSafe(rel)+" (protected path)")
		return "ERROR: " + core.LogSafe(rel) + " matches a protected pattern (key material / user-configured). The agent may not write it; ask the user to change it themselves if needed."
	}
	// Models sometimes try to "create a directory" by writing a bare
	// directory path; that creates a file that then blocks the real
	// writes, so reject it with a corrective message.
	if strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, "\\") {
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (directory path)", core.LogSafe(rel)))
		return "ERROR: path is a directory. Directories are created automatically when you write a file inside them; write a file instead."
	}
	// Empty or placeholder content is a hallucination tripwire.
	content := a.str("content")
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || (strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n")) {
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (empty/placeholder content)", core.LogSafe(rel)))
		return "ERROR: empty or placeholder content rejected. Write the file's FULL, final content."
	}
	path, err := s.resolve(rel)
	if err != nil {
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (%v)", core.LogSafe(rel), err))
		return "ERROR: " + err.Error()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "ERROR: " + err.Error()
	}
	prevData, _ := os.ReadFile(path) // pre-WRITE content for the diff (.bak holds pre-SESSION, which may be older)
	overwrote, err := s.backup(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	overwriteDiff := ""
	if err := s.ApplyMutations([]SandboxMutation{{Path: path, Data: []byte(content)}}); err != nil {
		return "ERROR: " + err.Error()
	}
	if overwrote {
		emitLineC(cYellow, fmt.Sprintf("  ✏ OVERWROTE %s (%d bytes, backup at %s)", path, len(content), s.backupDestination(path)))
		hunks := diffLines(string(prevData), content)
		emitDiffPair(hunks, useColor, 24)
		if d := renderDiff(hunks, false, 40); d != "" {
			overwriteDiff = "\nDiff vs the previous content:\n" + tail(d, 2048)
		}
	} else {
		emitLineC(cGreen, fmt.Sprintf("  ✏ created %s (%d bytes)", path, len(content)))
	}
	result := fmt.Sprintf("OK: wrote %d bytes to %s%s", len(content), rel, overwriteDiff)
	if out, ok := runHookContextForRuntime(a.context(), a.runtime(), "post_edit", map[string]string{"file": path}); !ok {
		result += "\nWARNING — post_edit hook failed:\n" + tail(out, 2048)
	}
	return result
}

func (s *Sandbox) toolEditFile(a toolArgs) string {
	rel := a.str("path")
	if isProtected(rel) {
		emitLineC(cRed, "  ✗ REJECTED edit of "+core.LogSafe(rel)+" (protected path)")
		return "ERROR: " + core.LogSafe(rel) + " matches a protected pattern (key material / user-configured). The agent may not modify it; ask the user to change it themselves if needed."
	}
	oldStr, newStr := a.str("old_str"), a.str("new_str")
	replaceAll, _ := a["replace_all"].(bool)
	if oldStr == "" {
		return "ERROR: old_str must not be empty. To create a new file, use write_file."
	}
	path, err := s.resolve(rel)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	content := string(data)
	n := strings.Count(content, oldStr)
	// Whitespace-forgiveness fallback: models frequently get indentation
	// subtly wrong. If the exact string isn't found, try matching with each
	// line's leading/trailing whitespace normalized. Only accept if the
	// relaxed match is unique — an ambiguous relaxed match is too risky to
	// apply blind.
	usedFuzzy := false
	if n == 0 {
		if fuzzyOld, ok := fuzzyFind(content, oldStr); ok {
			oldStr = fuzzyOld
			n = strings.Count(content, oldStr)
			usedFuzzy = true
		}
	}
	switch {
	case n == 0:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED edit of %s (old_str not found)", rel))
		return "ERROR: old_str not found in file. " + closestLines(string(data), oldStr) +
			"\nMatch the file's exact bytes (copy from the lines above), or rewrite the whole file with write_file."
	case n > 1 && !replaceAll:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED edit of %s (old_str appears %d times)", rel, n))
		return fmt.Sprintf("ERROR: old_str appears %d times; it must be unique. Include more surrounding context to disambiguate, or set replace_all=true to replace all %d occurrences.", n, n)
	}
	if _, err := s.backup(path); err != nil {
		return "ERROR: " + err.Error()
	}
	count := 1
	if replaceAll {
		count = n
	}
	updated := strings.Replace(content, oldStr, newStr, count)
	if err := s.ApplyMutations([]SandboxMutation{{Path: path, Data: []byte(updated)}}); err != nil {
		return "ERROR: " + err.Error()
	}
	fuzzyNote := ""
	if usedFuzzy {
		fuzzyNote = " [whitespace-normalized match]"
	}
	emitLineC(cYellow, fmt.Sprintf("  ✏ EDITED %s (%d replacement(s), backup at %s)%s", path, count, s.backupDestination(path), fuzzyNote))
	hunks := diffLines(content, updated)
	emitDiffPair(hunks, useColor, 24)
	result := fmt.Sprintf("OK: replaced %d occurrence(s) in %s%s", count, rel, fuzzyNote)
	// The model gets the diff too: "OK" tells it nothing about whether the
	// edit landed where it thought — the hunks do.
	if d := renderDiff(hunks, false, 40); d != "" {
		result += "\nDiff of the change:\n" + tail(d, 2048)
	}
	if out, ok := runHookContextForRuntime(a.context(), a.runtime(), "post_edit", map[string]string{"file": path}); !ok {
		result += "\nWARNING — post_edit hook failed:\n" + tail(out, 2048)
	}
	return result
}

// closestLines is the difference between a model that fixes its match and a
// model that theorizes about "hidden characters" for three turns: when
// old_str isn't found, show the ACTUAL lines from the file that most
// resemble it, in Go %q syntax so every tab and space is visible. The real
// transcript failure this addresses: the file contained "Port     String"
// and the model searched for "Port     String," — a comma that was never
// there — five times, blind, because the error gave it nothing to compare
// against. Lines are ranked by longest-common-substring similarity, which
// keeps working when the model's mistake sits INSIDE the most distinctive
// token (exact-token search would find nothing, as in the comma case).
func closestLines(content, needle string) string {
	var probe string
	for _, nl := range strings.Split(needle, "\n") {
		if strings.TrimSpace(nl) != "" {
			probe = nl
			break
		}
	}
	if probe == "" {
		return "The old_str was empty or whitespace-only."
	}
	type scored struct {
		num  int
		line string
		s    int
	}
	var best []scored
	for i, l := range strings.Split(content, "\n") {
		if s := lcsLen(l, probe); s > 0 {
			best = append(best, scored{i + 1, l, s})
		}
	}
	sort.SliceStable(best, func(a, b int) bool { return best[a].s > best[b].s })
	// Require meaningful overlap — half the probe, capped so long probes
	// with a genuinely similar line still qualify.
	minScore := len(probe) / 2
	if minScore > 12 {
		minScore = 12
	}
	var hits []string
	for _, c := range best {
		if c.s < minScore || len(hits) == 3 {
			break
		}
		hits = append(hits, fmt.Sprintf("  line %d: %q", c.num, c.line))
	}
	if len(hits) == 0 {
		return "Nothing in the file resembles the old_str — re-read the file; it may have changed since you last saw it."
	}
	return fmt.Sprintf("Closest lines in the file (Go quoting: \\t is a tab):\n%s", strings.Join(hits, "\n"))
}

// lcsLen returns the length of the longest common substring of a and b.
func lcsLen(a, b string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	// Guard against pathological inputs: lcsLen is O(len(a)*len(b)) and only
	// used for "closest lines" edit diagnostics, so cap it well below any size
	// where len(b)+1 could overflow or the quadratic cost would matter.
	const maxLCSInput = 1 << 20 // 1 MiB per side
	if len(a) > maxLCSInput || len(b) > maxLCSInput {
		return 0
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	max := 0
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
				if cur[j] > max {
					max = cur[j]
				}
			} else {
				cur[j] = 0
			}
		}
		prev, cur = cur, prev
	}
	return max
}

// fuzzyFind looks for a block in content that matches want ignoring each
// line's leading/trailing whitespace. Returns the ACTUAL substring from
// content (so the caller can do a normal Replace) and whether the relaxed
// match was found and unique.
func fuzzyFind(content, want string) (string, bool) {
	wantLines := strings.Split(want, "\n")
	norm := func(s string) string { return strings.TrimSpace(s) }
	contentLines := strings.Split(content, "\n")
	var matchStart []int // starting line indices of candidate matches
	for i := 0; i+len(wantLines) <= len(contentLines); i++ {
		ok := true
		for j := range wantLines {
			if norm(contentLines[i+j]) != norm(wantLines[j]) {
				ok = false
				break
			}
		}
		if ok {
			matchStart = append(matchStart, i)
		}
	}
	if len(matchStart) != 1 {
		return "", false // not found, or ambiguous — don't guess
	}
	i := matchStart[0]
	actual := strings.Join(contentLines[i:i+len(wantLines)], "\n")
	return actual, true
}

func (s *Sandbox) toolListDir(a toolArgs) string {
	path, err := s.resolve(a.str("path"))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() {
			b.WriteString(e.Name() + "/\n")
		} else {
			b.WriteString(e.Name() + "\n")
		}
	}
	if b.Len() == 0 {
		return "(empty directory)"
	}
	return b.String()
}

func (s *Sandbox) toolGlob(a toolArgs) string {
	pattern := strings.TrimSpace(a.str("pattern"))
	if pattern == "" {
		return "ERROR: pattern must not be empty"
	}
	root, err := s.resolve(a.str("path"))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	const maxMatches = 500
	skip := map[string]bool{".git": true, "node_modules": true, ".vscode": true, "vendor": true}
	var b strings.Builder
	matches := 0
	skipped := 0
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped++
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if matches >= maxMatches {
			return filepath.SkipAll
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow a link out of the sandbox
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if ok, _ := filepath.Match(pattern, d.Name()); ok {
			relp, _ := filepath.Rel(root, p)
			b.WriteString(relp + "\n")
			matches++
		}
		return nil
	})
	if matches == 0 {
		if skipped > 0 {
			return fmt.Sprintf("(no files match; %d unreadable path(s) skipped)", skipped)
		}
		return "(no files match)"
	}
	if matches >= maxMatches {
		b.WriteString("...[match limit reached; narrow the pattern or path]\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "...[%d unreadable path(s) skipped]\n", skipped)
	}
	return b.String()
}

// gitSearchablePaths returns the set of absolute paths that Git considers
// part of the work tree: tracked files plus untracked files that are not
// ignored. It returns nil outside a repository or when Git fails, so the
// caller can fall back to a full filesystem walk. Generated artifacts such
// as .bak files and build output are omitted when they are ignored.
func gitSearchablePaths(ctx context.Context, root string) map[string]bool {
	out, code, err := ExecGitReadContext(ctx, root, "ls-files", "-co", "--exclude-standard")
	if err != nil || code != 0 {
		return nil
	}
	paths := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		paths[filepath.Join(root, filepath.FromSlash(line))] = true
	}
	if len(paths) == 0 {
		return nil
	}
	return paths
}

func (s *Sandbox) toolSearchFiles(a toolArgs) string {
	re, err := regexp.Compile(a.str("pattern"))
	if err != nil {
		return "ERROR: invalid regex: " + err.Error()
	}
	root, err := s.resolve(a.str("path"))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	const (
		maxMatches  = 200
		maxFileSize = 1 << 20 // skip files over 1MB
	)
	var b strings.Builder
	matches := 0
	skipped := 0
	// In a Git work tree, search only tracked files plus untracked files
	// that Git would not ignore. This keeps generated output, .bak files,
	// and ignored secrets out of the model's context. Outside a repository,
	// or when Git is unavailable, fall back to the full walk.
	searchable := gitSearchablePaths(a.context(), root)
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped++
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if matches >= maxMatches {
			return filepath.SkipAll
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow a link out of the sandbox
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".vscode":
				return filepath.SkipDir
			}
			return nil
		}
		if searchable != nil && !searchable[p] {
			return nil // Git-ignored or untracked generated file
		}
		if info, err := d.Info(); err != nil || info.Size() > maxFileSize {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 512)], 0) != -1 {
			return nil // unreadable or binary
		}
		relp, _ := filepath.Rel(root, p)
		for i, line := range strings.Split(string(data), "\n") {
			if matches >= maxMatches {
				break
			}
			if re.MatchString(line) {
				if len(line) > 200 {
					line = line[:200] + "..."
				}
				fmt.Fprintf(&b, "%s:%d: %s\n", relp, i+1, strings.TrimSpace(line))
				matches++
			}
		}
		return nil
	})
	if matches == 0 {
		if skipped > 0 {
			return fmt.Sprintf("(no matches; %d unreadable path(s) skipped)", skipped)
		}
		return "(no matches)"
	}
	if matches >= maxMatches {
		b.WriteString("...[match limit reached; narrow the pattern or path]\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "...[%d unreadable path(s) skipped]\n", skipped)
	}
	return b.String()
}

func (s *Sandbox) toolTree(a toolArgs) string {
	root, err := s.resolve(a.str("path"))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	maxDepth := a.num("depth")
	if maxDepth <= 0 {
		maxDepth = 3
	}
	skip := map[string]bool{".git": true, "node_modules": true, ".vscode": true, "vendor": true, "dist": true, "build": true}
	const maxEntries = 500
	var b strings.Builder
	count := 0
	var walk func(dir, prefix string, depth int) bool // returns false if truncated
	walk = func(dir, prefix string, depth int) bool {
		if depth > maxDepth {
			return true
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		// dirs first, then files, each alphabetical (ReadDir already sorts)
		var dirs, files []os.DirEntry
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, e)
			} else {
				files = append(files, e)
			}
		}
		ordered := append(dirs, files...)
		for i, e := range ordered {
			if count >= maxEntries {
				b.WriteString(prefix + "…[tree truncated at 500 entries]\n")
				return false
			}
			last := i == len(ordered)-1
			branch, cont := "├── ", "│   "
			if last {
				branch, cont = "└── ", "    "
			}
			name := e.Name()
			if e.IsDir() {
				if skip[name] {
					b.WriteString(prefix + branch + name + "/ …(skipped)\n")
					count++
					continue
				}
				b.WriteString(prefix + branch + name + "/\n")
				count++
				if !walk(filepath.Join(dir, name), prefix+cont, depth+1) {
					return false
				}
			} else {
				b.WriteString(prefix + branch + name + "\n")
				count++
			}
		}
		return true
	}
	b.WriteString(root + "\n")
	walk(root, "", 1)
	return b.String()
}

func (s *Sandbox) toolFetchURL(a toolArgs) string {
	raw := strings.TrimSpace(a.str("url"))
	u, err := validateFetchURL(raw)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	raw = u.String()
	// Human in the loop: fetching hits the network, so always confirm
	// (except in non-interactive -yes mode, where there's no one to ask).
	if assumeYes {
		emitLineC(cDim, "  🌐 "+core.LogSafe(raw)+" (auto-approved: -yes)")
	} else {
		emitLineC(cCyan, "  🌐 "+core.LogSafe(raw))
		notifyApproval("fetch " + raw)
		if a.runtime().Approvals().requestWithoutAlways(raw, "fetch") == approveDeny {
			emitLine("    (declined)")
			return "User declined to fetch this URL."
		}
	}
	ctx, cancel := operationContextFrom(a.context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	req.Header.Set("User-Agent", "agent-cli/1.0")
	resp, err := fetchClient().Do(req)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = 100 * 1024
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	text := string(body)
	truncated := ""
	if len(text) > limit {
		text = text[:limit]
		truncated = "\n...[truncated at 100KB]"
	}
	emitLineC(cDim, fmt.Sprintf("    (fetched %d bytes, HTTP %d)", len(body), resp.StatusCode))
	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		text = htmlToText(text)
	}
	return fmt.Sprintf("HTTP %d, %s\n\n%s%s", resp.StatusCode, contentType, text, truncated)
}

// htmlToText extracts readable text from an HTML document with the standard
// library only. fetch_url must not return raw markup: a page can be 100 KB of
// tags around a few paragraphs, which wastes the model's context. The
// extractor drops script, style, head, and comment content, turns block
// boundaries into newlines, decodes entities, and collapses whitespace. It
// is intentionally small and not a full HTML5 parser.
func htmlToText(src string) string {
	var out strings.Builder
	// skipTag is the raw-text element whose content is not prose. Only the
	// closing tag of that same element ends the skip.
	skipTag := ""
	for i := 0; i < len(src); {
		if src[i] != '<' {
			next := strings.IndexByte(src[i:], '<')
			if next < 0 {
				next = len(src) - i
			}
			if skipTag == "" {
				out.WriteString(html.UnescapeString(src[i : i+next]))
			}
			i += next
			continue
		}
		end := strings.IndexByte(src[i:], '>')
		if end < 0 {
			break // truncated tag at end of input
		}
		tag := src[i+1 : i+end]
		i += end + 1
		if strings.HasPrefix(tag, "!--") {
			// A comment can contain '>' characters. When the first '>' did
			// not close the comment, skip to the real "-->" terminator.
			if !strings.HasSuffix(strings.TrimSpace(tag), "--") {
				if closeRel := strings.Index(src[i:], "-->"); closeRel >= 0 {
					i += closeRel + 3
				}
			}
			continue
		}
		trimmed := strings.TrimSpace(tag)
		closing := strings.HasPrefix(trimmed, "/")
		name := strings.ToLower(strings.TrimPrefix(trimmed, "/"))
		if idx := strings.IndexAny(name, " \t\r\n/"); idx >= 0 {
			name = name[:idx]
		}
		if skipTag != "" {
			if closing && name == skipTag {
				skipTag = ""
			}
			continue
		}
		switch name {
		case "script", "style", "head", "template", "noscript", "svg":
			if !closing {
				skipTag = name
			}
			continue
		case "br", "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6",
			"section", "article", "header", "footer", "ul", "ol", "table", "pre",
			"blockquote", "hr", "title":
			out.WriteByte('\n')
		}
	}
	lines := strings.Split(out.String(), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// execShell runs a command via bash in dir with the shared timeout, killing
// the WHOLE process group on timeout — exec.CommandContext alone kills only
// bash itself, leaving grandchildren (a hung test binary, a dev server)
// running orphaned. With live=true, output streams to the terminal (dimmed)
// as it happens — no dead air during a two-minute build — while still being
// captured in full for the tool result. Returns combined output and the exit
// code; exitCode is -1 for timeouts and other non-exit errors. (Setpgid is
// Linux/WSL2-only, which is where this agent lives.)
// ExecArgv runs a command as a direct argv vector — NO shell — so arguments
// are passed verbatim and shell metacharacters (;, |, `, $(), &) in an
// argument are inert. Use this (not ExecShell) for tools that invoke a FIXED
// program with data arguments derived from model/user input (e.g. the git
// tools): it eliminates command injection by construction. Returns combined
// stdout+stderr, the exit code, and any error. The command timeout and the
// VetCommand backstop still apply.
func ExecArgv(dir string, name string, args ...string) (string, int, error) {
	return ExecArgvContext(RuntimeContext(), dir, name, args...)
}

// ExecArgvContext is ExecArgv with the caller's operation context.
func ExecArgvContext(parent context.Context, dir string, name string, args ...string) (string, int, error) {
	ctx, cancel := operationContextFrom(parent, commandTimeout)
	defer cancel()
	// VetCommand guards the reconstructed command line as defense-in-depth,
	// consistent with ExecShell; argv exec already prevents metachar injection.
	if err := core.VetCommand(name + " " + strings.Join(args, " ")); err != nil {
		return "", -1, err
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = commandEnvironment()
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
			err = nil // a non-zero exit is not a Go error for our callers
		} else {
			code = -1
		}
	}
	return string(out), code, err
}

func ExecShell(cmdStr, dir string, live bool) (string, int, error) {
	return ExecShellContext(RuntimeContext(), cmdStr, dir, live)
}

// ExecShellContext is ExecShell with the caller's operation context.
func ExecShellContext(parent context.Context, cmdStr, dir string, live bool) (string, int, error) {
	ctx, cancel := operationContextFrom(parent, commandTimeout)
	defer cancel()
	// Defense-in-depth backstop: block a small set of catastrophic,
	// irreversible commands (rm -rf /, fork bombs, disk-format/dd, curl|sh)
	// even if they somehow reach here. This is NOT the primary control —
	// that's the human approval gate in toolRunCommand — but it guards against
	// a destructive mistake slipping through.
	if err := core.VetCommand(cmdStr); err != nil {
		return "", -1, err
	}
	// Running a model-proposed shell command is the core, intended function of
	// this agent. It deliberately uses the platform shell (Git Bash on Windows,
	// bash -lc elsewhere) so real dev workflows (pipes, redirects, env) work.
	// The security controls are (1) the approval gate in toolRunCommand —
	// mutating commands are declined by default and require explicit y/always
	// plus an optional pre_command hook — and (2) VetCommand above. Static
	// analysers flag this exec as command-injection because a dynamic string
	// reaches the shell; that is inherent to a command-running agent and is
	// accepted per SECURITY.md.
	shell, shellArgs := shellCommand(cmdStr)
	cmd := exec.CommandContext(ctx, shell, shellArgs...)
	cmd.Dir = dir
	cmd.Env = commandEnvironment()
	setProcessGroup(cmd)            // platform-specific: kill the whole process tree on cancel
	cmd.WaitDelay = 5 * time.Second // don't block forever on inherited pipes
	const outputLimit = 100 * 1024
	buf := newTailBuffer(outputLimit)
	var liveWriter *viewportWriter
	if live && outputIsTerminal() {
		// Stream through a bounded, sanitized line writer. Raw command
		// output otherwise hard-wraps at the terminal edge, losing the
		// command/result boundaries and producing an unreadable wall.
		liveWriter = newViewportWriter(layoutWidth, tint(cDim, "  │ "))
		w := io.MultiWriter(buf, liveWriter)
		cmd.Stdout, cmd.Stderr = w, w
	} else if live {
		w := io.MultiWriter(buf, EngineWriter())
		cmd.Stdout, cmd.Stderr = w, w
	} else {
		cmd.Stdout, cmd.Stderr = buf, buf
	}
	err := cmd.Run()
	if liveWriter != nil {
		liveWriter.Flush()
	}
	// Only the tail is retained. Build/test output can be unbounded; keeping
	// the end preserves failures and summaries without holding the whole log.
	result := buf.String()
	if err != nil {
		// Order matters: a timed-out command also surfaces as an ExitError
		// (the group was SIGKILLed), so the context check must come first.
		if ctx.Err() == context.DeadlineExceeded {
			return result, -1, fmt.Errorf("command timed out after %v and was killed (with its process group)", commandTimeout)
		}
		if ctx.Err() != nil {
			return result, -1, context.Canceled
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return result, ee.ExitCode(), nil
		}
		return result, -1, err
	}
	return result, 0, nil
}

// AuthorizeCommand is the single gate for anything that executes code: allow
// rules, approval prompt, then the pre_command hook. It returns "" to proceed
// or the refusal text for the model.
func (s *Sandbox) AuthorizeCommand(cmdStr string) string {
	return s.AuthorizeCommandContext(RuntimeContext(), cmdStr)
}

// AuthorizeCommandContext is AuthorizeCommand with the active turn context.
func (s *Sandbox) AuthorizeCommandContext(ctx context.Context, cmdStr string) string {
	rt := RuntimeFromContext(ctx)
	// Human in the loop: mutating commands need explicit approval.
	// Read-only commands on the allowlist run without the prompt.
	if builtinAutoApprovedIn(cmdStr, s.Root) {
		emitLineC(cDim, commandStatusLine("  $ ", cmdStr, " (auto: read-only)"))
	} else if _, ok := userAllowAutoApproveIn(cmdStr, s.Root); ok {
		emitLineC(cDim, commandStatusLine("  $ ", cmdStr, " (auto: allow rule)"))
	} else if assumeYes {
		emitLineC(cDim, commandStatusLine("  $ ", cmdStr, " (auto: -yes)"))
	} else {
		emitLineC(cDim, commandStatusLine("  $ ", cmdStr, ""))
		notifyApproval("run: " + cmdStr)
		switch rt.Approvals().requestCommand(cmdStr, s.Root) {
		case approveOnce:
			emitLine("    ✓ approved: run once")
		case approveAlways:
			if msg := appendExactAllow(cmdStr, s.Root); msg != "" {
				emitLine("    (allowlist error: " + msg + " — running once anyway)")
			} else {
				emitLine("    ✓ approved: always allow exact")
				emitLineC(cDim, "    (allow rule saved — /allow to manage)")
			}
		default:
			emitLine("    ✗ denied: nothing ran")
			return "User declined to run this command. Do not retry it; ask the user what to do instead if needed."
		}
	}
	if out, ok := runHookContextForRuntime(ctx, rt, "pre_command", map[string]string{"cmd": cmdStr}); !ok {
		emitLineC(cYellow, "  ✗ blocked by pre_command hook")
		return "ERROR: blocked by the user's pre_command hook:\n" + tail(out, 2048)
	}
	return ""
}

func (s *Sandbox) toolRunCommand(a toolArgs) string {
	cmdStr := strings.TrimSpace(a.str("command"))
	if cmdStr == "" {
		return "ERROR: empty command"
	}
	ctx := a.context()
	if refusal := s.AuthorizeCommandContext(ctx, cmdStr); refusal != "" {
		return refusal
	}
	if gitArgs, ok := parseGitReadArgv(cmdStr); ok {
		// Git reads stay on the silent path only when repository-controlled
		// executable helpers cannot run. Execute the original argv directly,
		// bypassing shell functions, aliases, and Bash startup files.
		result, exitCode, err := ExecGitReadContext(ctx, s.Root, gitArgs...)
		if err != nil {
			return fmt.Sprintf("ERROR: %v\n%s", err, result)
		}
		return fmt.Sprintf("exit code: %d\n%s", exitCode, result)
	}
	result, exitCode, err := ExecShellContext(ctx, cmdStr, s.Root, true)
	if err != nil {
		return fmt.Sprintf("ERROR: %v\n%s", err, result)
	}
	return fmt.Sprintf("exit code: %d\n%s", exitCode, result)
}

// Summary prints every file modified this session, deduplicated in order.
func (s *Sandbox) Summary() {
	paths := s.ModifiedFiles()
	if len(paths) == 0 {
		emitLine("\nNo files were modified this session.")
		return
	}
	emitLine("\nFiles modified this session:")
	seen := map[string]bool{}
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			emitLine("  " + p)
		}
	}
	emitLine("(overwritten/edited files are backed up under ~/.agent/backups)")
}
