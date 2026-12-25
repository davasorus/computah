package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// engine_api.go is the exported surface the presentation packages (tui, web)
// use. It deliberately exposes SNAPSHOTS and methods, never the engine's
// internal mutexes or mutable globals, so package boundaries stay clean.

// StatsSnapshot is an immutable view of the cumulative request stats, safe to
// read from another package without touching the recorder's lock.
type StatsSnapshot struct {
	Requests   int
	PromptTk   int
	GenTk      int
	ThinkTk    int
	LastTTFBms int64
	CostUSD    float64 // estimated session cost; 0 when pricing isn't configured
}

// Stats returns a locked snapshot of the current stats recorder.
func Stats() StatsSnapshot {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	return StatsSnapshot{
		Requests:   stats.requests,
		PromptTk:   stats.promptTk,
		GenTk:      stats.genTk,
		ThinkTk:    stats.thinkTk,
		LastTTFBms: stats.lastTTFB.Milliseconds(),
		CostUSD:    stats.sessionCostUSD(),
	}
}

// TodoItem is one entry in the agent's working todo list.
type TodoItem = todoItem

// ContextSnapshot returns the estimated token use of messages and the
// configured auto-compact budget.
func ContextSnapshot(messages []Message) (int, int) {
	return estimateTokens(messages), autoCompactTokens
}

// BranchStatus returns the current branch and dirty marker for a workdir. It
// returns an empty string outside a Git repository.
func BranchStatus(root string) string {
	r := ExecGitReadResult(root, "rev-parse", "--abbrev-ref", "HEAD")
	if !r.OK() {
		return ""
	}
	branch := strings.TrimSpace(r.Output)
	status := ExecGitReadResult(root, "status", "--porcelain")
	dirty := ""
	if status.OK() && strings.TrimSpace(status.Output) != "" {
		dirty = "*"
	}
	return branch + dirty
}

// Todos returns a copy of the current todo list.
func Todos() []TodoItem {
	return currentTodos()
}

// ApprovalDecision mirrors the internal approval outcome type for the web UI.
type ApprovalDecision = approvalDecision

// SubmitWebApproval resolves a pending browser-routed approval and reports
// whether the action permits the requested durable approval.
func SubmitWebApproval(id string, d ApprovalDecision) ApprovalAnswer {
	return approvals.answerWeb(id, d)
}

// AnswerWebApproval resolves a pending browser-routed approval. Returns true if
// the id matched a pending request and the requested decision was accepted.
func AnswerWebApproval(id string, d ApprovalDecision) bool {
	return SubmitWebApproval(id, d) == ApprovalAccepted
}

// SetApprovalWeb routes tool approvals to the browser (headless mode).
func SetApprovalWeb() { setApprovalMode(approvalWeb) }

// SetApprovalTUI routes tool approvals through the Bubble Tea owner. The
// handler must send the request to the TUI event loop and return the
// user's decision. It must not read terminal stdin. allowAlways is false
// when the action has no durable approval rule.
func SetApprovalTUI(handler func(id, prompt, tool string, allowAlways bool) ApprovalDecision) {
	if handler == nil {
		setTUIApprovalHandler(nil)
		return
	}
	setTUIApprovalHandler(func(id, prompt, tool string, allowAlways bool) approvalDecision {
		return handler(id, prompt, tool, allowAlways)
	})
}

// SetApprovalTerminal restores terminal approval for non-TUI callers.
func SetApprovalTerminal() { setTUIApprovalHandler(nil) }

var UseTTY = useTTY

// Approval decision constants for the web UI.
const (
	ApproveOnce   = approveOnce
	ApproveAlways = approveAlways
	ApproveDeny   = approveDeny
)

// NewSessionStore creates a session store rooted at the given directory.
func NewSessionStore(root string) *SessionStore { return newSessionStore(root) }

// CompleteLine exposes the REPL tab-completer for the TUI input.
func CompleteLine(line string, pos int, key rune) (string, int, bool) {
	return completeLine(line, pos, key)
}

// CompletionChoices returns ambiguous candidates for a TUI completion request.
// It uses the same command and path resolution as CompleteLine, but never
// writes to the REPL's terminal.
func CompletionChoices(line string, pos int) []string {
	if pos < 0 || pos > len(line) {
		return nil
	}
	head := line[:pos]
	start := strings.LastIndexAny(head, " \t") + 1
	word := head[start:]
	if word == "" {
		return nil
	}
	command := strings.HasPrefix(word, "/") && start == 0
	cands := completionCandidates(word, command)
	if len(cands) == 0 && command && filepath.IsAbs(word) {
		cands = completionCandidates(word, false)
	}
	if len(cands) < 2 {
		return nil
	}
	return append([]string(nil), cands...)
}

// HistoryEntries returns the shared REPL/TUI history, oldest first.
func HistoryEntries() []string {
	h := newFileHistory()
	return append([]string(nil), h.entries...)
}

// AppendHistory persists one submitted line in the shared history file.
func AppendHistory(entry string) { newFileHistory().Add(entry) }

// SilenceStdout tells the stdout subscriber whether to suppress output (the
// TUI owns the screen and silences it).
func SilenceStdout(silent bool) { stdoutSub.silent = silent }

// VerifyCommand returns the configured post-turn verify command ("" if none).
func VerifyCommand() string { return runtimeVerifyCommand() }

// SetTodos replaces the current todo list. Primarily for tests and headless
// setup; normal updates flow through the update_todos tool.
func SetTodos(items []TodoItem) { setTodos(items) }

// --- tool-plugin API: lets tool packages (decision, structured, embed) live
// outside the engine while still registering into its tool registry. ---

// ToolArgs is the argument map passed to a tool handler.
type ToolArgs = toolArgs

// Resolve resolves a possibly-relative path against the sandbox root, applying
// the sandbox's safety checks. Exported for out-of-package tool handlers.
func (s *Sandbox) Resolve(p string) (string, error) { return s.resolve(p) }

// Backup snapshots a file before modification (for undo). Exported for
// out-of-package tool handlers.
func (s *Sandbox) Backup(path string) (bool, error) { return s.backup(path) }

// RegisterTools adds tools to the engine's registry (idempotent by name).
func RegisterTools(ts ...Tool) { registerTools(ts...) }

// MarkReadOnly flags a tool name as read-only (safe under plan mode, eligible
// for parallel execution).
func MarkReadOnly(name string) { setToolReadOnly(name, true) }

// ToolRegistrations are functions that register tools into the engine at
// startup. Tool packages append their registrar here (via cmd wiring) so the
// engine never imports them. Run invokes each after built-ins are registered.
var ToolRegistrations []func()

// runToolRegistrations invokes every registered tool-provider hook.
func runToolRegistrations() {
	for _, reg := range ToolRegistrations {
		if reg != nil {
			reg()
		}
	}
}

// RebuildToolSchemas regenerates the cached JSON schemas after tools are
// registered. Tool packages call this at the end of their registrar.
func RebuildToolSchemas() { buildToolSchemas() }

// Str returns the string value for key (exported accessor for out-of-package
// tool handlers).
func (a ToolArgs) Str(key string) string { return a.str(key) }

// Num returns the int value for key.
func (a ToolArgs) Num(key string) int { return a.num(key) }

// Context returns the turn-scoped context for this tool call. External tool
// packages must derive subprocesses, HTTP requests, and hooks from it so
// Ctrl+C reaches the complete operation.
func (a ToolArgs) Context() context.Context { return a.context() }

// Public returns model-supplied arguments without internal dispatch metadata.
func (a ToolArgs) Public() map[string]any { return a.public() }

// HTTPClient is the shared HTTP client (long timeout for model calls),
// exported for tool packages that make their own requests.
func HTTPClient() *http.Client { return httpClient }

// --- more engine internals exposed for out-of-package tool handlers ---

// CurBaseURL returns the current model server base URL.
func CurBaseURL() string { return runtimeBaseURL() }

// IsProtected reports whether a repo-relative path is protected from edits.
func IsProtected(rel string) bool { return isProtected(rel) }

// ClosestLines returns the lines in content most similar to needle (for edit
// rejection diagnostics).
func ClosestLines(content, needle string) string { return closestLines(content, needle) }

// WriteAtomic writes data to path atomically (temp + rename).
func WriteAtomic(path string, data []byte) error { return writeAtomic(path, data) }

// RunHook runs a configured lifecycle hook by name.
func RunHook(name string, repl map[string]string) (string, bool) { return runHook(name, repl) }

// RunHookContext runs a configured lifecycle hook under the active turn.
func RunHookContext(ctx context.Context, name string, repl map[string]string) (string, bool) {
	return runHookContext(ctx, name, repl)
}

// SetAuth applies the configured model API credentials to req.
func SetAuth(req *http.Request) { setAuth(req) }

// --- registry test-support (used by tool-package tests) ---

// RegistrySnapshot captures the tool registry state for save/restore in tests.
type RegistrySnapshot struct {
	reg []Tool
	idx map[string]Tool
}

// SnapshotRegistry returns the current registry state.
func SnapshotRegistry() RegistrySnapshot {
	registryMu.RLock()
	defer registryMu.RUnlock()
	idx := make(map[string]Tool, len(toolByName))
	for k, v := range toolByName {
		idx[k] = v
	}
	return RegistrySnapshot{reg: append([]Tool(nil), registry...), idx: idx}
}

// RestoreRegistry restores a previously captured registry state.
func RestoreRegistry(s RegistrySnapshot) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry, toolByName = s.reg, s.idx
	buildToolSchemasLocked()
}

// ResetRegistry clears the registry (tests set up a known state after).
func ResetRegistry() {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry, toolByName = nil, map[string]Tool{}
}

// LookupTool returns a registered tool by name.
func LookupTool(name string) (Tool, bool) { return lookupRegisteredTool(name) }

// DeleteTool removes a tool from the registry by name.
func DeleteTool(name string) {
	registryMu.Lock()
	defer registryMu.Unlock()
	delete(toolByName, name)
}

// UnregisterTools removes tools by name from the registry (used by tests and
// the tool-dedup path).
func UnregisterTools(names ...string) { unregisterTools(names...) }

// SetHooks replaces the lifecycle hooks map (used by tests).
func SetHooks(h map[string]string) { hooks = h }

// Hooks returns the current lifecycle hooks map (used to save/restore in tests).
func Hooks() map[string]string { return hooks }

// activeSessionStore holds the session store for the running agent so
// presentation surfaces (the web dashboard) can browse sessions without the
// store being threaded through their constructors. Set once in main, read-only
// thereafter — consistent with curModel and friends.
var activeSessionStore *SessionStore

// SetActiveSessionStore records the running agent's session store. Called once
// at startup.
func SetActiveSessionStore(st *SessionStore) { activeSessionStore = st }

// ActiveSessionStore returns the running agent's session store, or nil if none
// is set (e.g. persistence unavailable).
func ActiveSessionStore() *SessionStore { return activeSessionStore }

// SessionSummary is a structured, exported view of one persisted session for
// surfaces outside the agent package (the web dashboard). It mirrors what the
// CLI's `/sessions` list shows, but as data instead of printed text.
type SessionSummary struct {
	Name     string `json:"name"`     // session file name without .jsonl
	Title    string `json:"title"`    // model-written title, or a prompt excerpt
	Messages int    `json:"messages"` // message count
	Latest   bool   `json:"latest"`   // true for the newest session
}

// SessionSummaries returns the persisted sessions for this store's directory,
// newest first — the data behind the dashboard's session browser. Returns nil
// when persistence is unavailable or there are no sessions.
func (st *SessionStore) SessionSummaries() []SessionSummary {
	if st.dir == "" {
		return nil
	}
	names := st.sessionNames()
	out := make([]SessionSummary, 0, len(names))
	for i, name := range names {
		full := filepath.Join(st.dir, name)
		msgs, label := st.sessionMetadata(name)
		if t := sessionTitle(full); t != "" {
			label = t // model-written title beats a raw prompt excerpt
		}
		if label == "" {
			label = "(empty)"
		}
		out = append(out, SessionSummary{
			Name:     strings.TrimSuffix(name, ".jsonl"),
			Title:    label,
			Messages: msgs,
			Latest:   i == 0,
		})
	}
	return out
}

// sessionMetadata returns the message count and first real user-prompt label
// for one session. It scans only appended bytes after the first call and
// skips the system prompt. A partial final line is retried on the next poll.
func (st *SessionStore) sessionMetadata(name string) (int, string) {
	full := filepath.Join(st.dir, name)
	info, err := os.Stat(full)
	if err != nil {
		return 0, ""
	}
	key := filepath.Clean(full)

	st.summaryMu.Lock()
	defer st.summaryMu.Unlock()
	if st.summaryCache == nil {
		st.summaryCache = map[string]sessionSummaryCache{}
	}
	cached, cacheHit := st.summaryCache[key]

	f, err := os.Open(full)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = f.Close() }()
	openedInfo, err := f.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return 0, ""
	}
	info = openedInfo

	// Verify bounded content probes even when size and mtime match. A restored
	// backup can preserve both while changing the transcript. Probe reads do
	// not count toward summaryBytesRead: that counter tracks JSONL scanning.
	sameFile := cacheHit && cached.fileInfo != nil && os.SameFile(cached.fileInfo, info)
	probesOK := sameFile && cached.offset == cached.size &&
		(cached.size == 0 || len(cached.probes) > 0) &&
		sessionProbesMatch(f, cached.probes)

	// Unchanged content: reuse the metadata without rescanning.
	if cacheHit && sameFile && probesOK && cached.size == info.Size() {
		cached.fileInfo = info
		st.summaryCache[key] = cached
		return cached.msgs, cached.label
	}

	// Appends can reuse the already-scanned prefix only when every stored
	// probe still matches. Any mismatch means a rewrite: rescan from zero.
	appendOnly := sameFile && probesOK && info.Size() > cached.size
	msgs, label := 0, ""
	offset := int64(0)
	if appendOnly {
		offset = cached.offset
		msgs, label = cached.msgs, cached.label
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return 0, ""
		}
	} else if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, ""
	}

	complete, scanned := scanSessionMetadata(f, &msgs, &label)
	st.summaryBytesRead += scanned
	if !complete {
		return msgs, label
	}

	// The file may have grown while we scanned it. Do not cache a snapshot
	// that does not match the state we actually consumed; the next poll will
	// retry from a fresh stat.
	after, err := f.Stat()
	if err != nil || after.Size() != info.Size() || offset+scanned != after.Size() {
		return msgs, label
	}
	probes, err := sessionProbes(f, after.Size())
	if err != nil {
		return msgs, label
	}
	cached = sessionSummaryCache{
		size:     after.Size(),
		fileInfo: after,
		offset:   offset + scanned,
		msgs:     msgs,
		label:    label,
		probes:   probes,
	}
	st.summaryCache[key] = cached
	return msgs, label
}

// scanSessionMetadata reads complete JSONL records from the current file
// position. It returns false for a partial final line so callers do not cache
// incomplete data. scanned is the exact number of bytes consumed.
func scanSessionMetadata(r io.Reader, msgs *int, label *string) (bool, int64) {
	br := bufio.NewReaderSize(r, 64*1024)
	var scanned int64
	for {
		line, err := readSummaryLine(br)
		// A non-newline-terminated final fragment is a crash-truncated write.
		// Leave it uncached so the next poll retries once it is complete.
		if err == io.EOF && len(line) > 0 {
			return false, scanned
		}
		if len(line) > 0 {
			scanned += int64(len(line))
			line = trimLineEnding(line)
			if len(line) > 0 {
				var m Message
				if json.Unmarshal(line, &m) != nil {
					return false, scanned
				}
				if m.Role != "system" {
					(*msgs)++
					if *label == "" && m.Role == "user" && !strings.HasPrefix(m.Content, "[") {
						*label = m.Content
						if len(*label) > 80 {
							*label = (*label)[:80] + "..."
						}
					}
				}
			}
		}
		switch err {
		case nil:
			continue
		case io.EOF:
			return true, scanned
		default:
			return false, scanned
		}
	}
}

// readSummaryLine reads one newline-delimited record with a hard cap matching
// the transcript loader. This prevents a corrupt file from growing memory
// without bound while the dashboard polls.
func readSummaryLine(r *bufio.Reader) ([]byte, error) {
	const maxLine = 16 * 1024 * 1024
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > maxLine {
			return line, errSummaryLineTooLong
		}
		line = append(line, frag...)
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, err
	}
}

var errSummaryLineTooLong = fmt.Errorf("session line exceeds 16 MiB")

func trimLineEnding(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line
}

// sessionProbes fingerprints bounded regions spread across the file. The
// probe set is stored with the metadata cache and rechecked on the next poll.
func sessionProbes(r io.ReaderAt, size int64) ([]sessionProbe, error) {
	if size <= 0 {
		return nil, nil
	}
	count := summaryProbeCount
	if size <= summaryProbeBytes {
		count = 1
	}
	span := size - summaryProbeBytes
	if span < 0 {
		span = 0
	}
	probes := make([]sessionProbe, 0, count)
	for i := 0; i < count; i++ {
		offset := int64(0)
		if count > 1 {
			offset = int64(i) * span / int64(count-1)
		}
		n := int64(summaryProbeBytes)
		if remaining := size - offset; remaining < n {
			n = remaining
		}
		buf := make([]byte, int(n))
		if _, err := r.ReadAt(buf, offset); err != nil && err != io.EOF {
			return nil, err
		}
		probes = append(probes, sessionProbe{
			offset: offset,
			size:   len(buf),
			hash:   sha256.Sum256(buf),
		})
	}
	return probes, nil
}

func sessionProbesMatch(r io.ReaderAt, probes []sessionProbe) bool {
	for _, p := range probes {
		buf := make([]byte, p.size)
		if _, err := r.ReadAt(buf, p.offset); err != nil && err != io.EOF {
			return false
		}
		if sha256.Sum256(buf) != p.hash {
			return false
		}
	}
	return true
}

// SessionTranscript returns the messages of a named session (without the
// .jsonl suffix) for display in the dashboard. The name is validated to be a
// bare session name — no path separators — so it can't escape the store dir.
func (st *SessionStore) SessionTranscript(name string) ([]Message, error) {
	if st.dir == "" {
		return nil, fmt.Errorf("session persistence unavailable")
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return nil, fmt.Errorf("invalid session name")
	}
	if !strings.HasSuffix(name, ".jsonl") {
		name += ".jsonl"
	}
	return loadSession(filepath.Join(st.dir, name), 1<<30)
}
