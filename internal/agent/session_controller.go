// SessionController is the canonical session and turn owner shared by the
// REPL, TUI, and headless frontends. Frontends submit operations; only this
// controller mutates the canonical transcript, runs the turn lifecycle, and
// persists state.
//
// The lifecycle is deliberately identical for every frontend:
// checkpoint → user message → model turn → verify loop → persist →
// notification → budget check → post_turn hook → optional auto-compact.
package agent

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// TurnResult describes one completed controller operation.
type TurnResult struct {
	Messages []Message
	Handled  bool
	Output   string
	ExitCode int
	Err      error
}

// SessionController owns canonical messages and serializes all operations
// that read or mutate them.
type SessionController struct {
	opMu       sync.Mutex
	shutdownMu sync.Mutex
	mu         sync.RWMutex

	baseURL  string
	model    string
	messages []Message
	sb       *Sandbox
	st       *SessionStore

	stopped  bool
	exitCode int

	turnObserver func()
}

// NewSessionController creates a controller with a defensive copy of the
// initial transcript.
func NewSessionController(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	if sb == nil {
		sb = &Sandbox{}
	}
	return &SessionController{
		baseURL:  baseURL,
		model:    model,
		sb:       sb,
		st:       st,
		messages: append([]Message(nil), messages...),
	}
}

// SetTurnObserver installs a test or frontend observer that runs after each
// successful prompt lifecycle. It does not replace the lifecycle.
func (c *SessionController) SetTurnObserver(fn func()) {
	c.mu.Lock()
	c.turnObserver = fn
	c.mu.Unlock()
}

func (c *SessionController) observer() func() {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.turnObserver
}

// Snapshot returns a copy of the canonical transcript.
func (c *SessionController) Snapshot() []Message {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Message(nil), c.messages...)
}

// Replace swaps the canonical transcript (used by /resume, /compact, fork).
func (c *SessionController) Replace(messages []Message) {
	c.mu.Lock()
	c.messages = append([]Message(nil), messages...)
	c.mu.Unlock()
}

// Append adds one canonical message.
func (c *SessionController) Append(m Message) {
	c.mu.Lock()
	c.messages = append(c.messages, m)
	c.mu.Unlock()
}

// SetModel changes the active model for subsequent turns.
func (c *SessionController) SetModel(model string) {
	c.mu.Lock()
	c.model = model
	c.mu.Unlock()
	curModel = model
}

// Model returns the active model.
func (c *SessionController) Model() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.model
}

// ExitCode returns the terminal status a frontend should propagate.
func (c *SessionController) ExitCode() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.exitCode
}

func (c *SessionController) setExitCode(code int) {
	c.mu.Lock()
	c.exitCode = code
	c.mu.Unlock()
}

// Persist writes the canonical transcript through the session store.
func (c *SessionController) Persist() {
	if c.st == nil {
		return
	}
	c.st.Append(c.Snapshot())
}

// Checkpoint records the tree before a prompt turn.
func (c *SessionController) Checkpoint(prompt string) {
	takeCheckpoint(c.sb.Root, prompt)
}

// Submit classifies one input line and executes the matching operation.
// Prompt turns receive the full lifecycle. Shell, file, and info operations
// use the same canonical message list and persistence path.
func (c *SessionController) Submit(input string) TurnResult {
	kind, arg := ClassifyInput(input)
	switch kind {
	case InputBlank:
		return TurnResult{Handled: true}
	case InputShell:
		return c.RunShell(arg)
	case InputFile:
		return c.AttachFile(arg)
	case InputCommand:
		return c.RunCommand(arg)
	default:
		return c.RunPrompt(arg)
	}
}

// RunPrompt executes a full model turn with the shared lifecycle.
func (c *SessionController) RunPrompt(text string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	return c.runPromptLocked(text, text)
}

// RunTurn is the controller-owned alias used by adapter code.
func (c *SessionController) RunTurn(text string) TurnResult { return c.RunPrompt(text) }

// RunPlan executes plan mode under the same lifecycle as a normal prompt.
func (c *SessionController) RunPlan(task string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	return c.runPlanLocked(task)
}

func (c *SessionController) runPlanLocked(task string) TurnResult {
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	c.Checkpoint("plan: " + task)
	turnStart := time.Now()
	modifiedBefore := c.sb.ModifiedCount()
	messages, turnErr := runPlanTurnResult(c.baseURL, c.Model(), c.sb, c.st, c.Snapshot(), task)
	c.Replace(messages)
	c.Persist()
	if turnErr == nil {
		messages, turnErr = c.runVerifyResult(c.Model(), messages, c.st, modifiedBefore)
	}
	c.Replace(messages)
	c.Persist()
	if turnErr != nil {
		c.setExitCode(1)
		return TurnResult{Messages: c.Snapshot(), Handled: true, Err: turnErr}
	}
	notifyTurnDone(time.Since(turnStart))
	checkBudget()
	c.runPostTurnHook()
	if fn := c.observer(); fn != nil {
		fn()
	}
	return TurnResult{Messages: c.Snapshot(), Handled: true, Err: c.stopErr()}
}

func (c *SessionController) runPostTurnHook() {
	out, ok := runHook("post_turn", nil)
	if !ok {
		core.EmitStatusC(cYellow, "  (post_turn hook failed)\n"+tail(out, 1024))
	} else if strings.TrimSpace(out) != "" {
		core.EmitStatusC(cDim, strings.TrimRight(out, "\n"))
	}
}

func (c *SessionController) runPromptLocked(text, checkpointPrompt string) TurnResult {
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	expanded, attached := expandFileRefs(text, c.sb.Root)
	if len(attached) > 0 {
		core.EmitStatusC(cDim, "  (attached: "+strings.Join(attached, ", ")+")")
	}
	c.Checkpoint(checkpointPrompt)
	turnStart := time.Now()
	modifiedBefore := c.sb.ModifiedCount()
	model := c.turnModel(text)

	c.mu.Lock()
	c.messages = append(c.messages, userMessage(expanded))
	c.mu.Unlock()
	core.EmitUser(expanded)

	messages := c.Snapshot()
	var turnErr error
	if contextV2 {
		// The model sees a distilled wire context; the canonical transcript
		// keeps full fidelity for sessions and resume.
		wire := distill(messages, c.sb)
		core.EmitStatusC(cDim, fmt.Sprintf("  (context v2: sending ~%dk distilled from ~%dk)",
			estimateTokens(wire)/1000, estimateTokens(messages)/1000))
		base := len(wire)
		out, err := c.runTurnResult(model, wire, &SessionStore{})
		turnErr = err
		messages = append(messages, out[base:]...)
	} else {
		messages, turnErr = c.runTurnResult(model, messages, c.st)
		c.Replace(messages)
		c.Persist() // autosave every turn — crashes lose nothing
	}
	if turnErr == nil {
		messages, turnErr = c.runVerifyResult(model, messages, c.st, modifiedBefore)
	}
	c.Replace(messages)
	c.Persist()

	if turnErr != nil {
		c.setExitCode(1)
		return TurnResult{Messages: c.Snapshot(), Handled: true, Err: turnErr}
	}

	notifyTurnDone(time.Since(turnStart))
	checkBudget()
	c.runPostTurnHook()
	if fn := c.observer(); fn != nil {
		fn()
	}

	// Keep long sessions bounded. This runs on the owner path so a frontend
	// cannot observe a partially compacted transcript.
	if estimateTokens(messages) > autoCompactTokens {
		core.EmitStatusC(cDim, fmt.Sprintf("  (context ~%d tokens — auto-compacting)", estimateTokens(messages)))
		messages = Compact(c.baseURL, auxModelFor(), messages, c.st)
		c.Replace(messages)
		c.Persist()
	}
	return TurnResult{Messages: c.Snapshot(), Handled: true, Err: c.stopErr()}
}

func (c *SessionController) stopErr() error {
	if RuntimeStopped() {
		c.setExitCode(1)
		return context.Canceled
	}
	return nil
}

func (c *SessionController) turnModel(input string) string {
	return modelForTurnWith(c.Model(), input)
}

func (c *SessionController) runTurn(model string, messages []Message) []Message {
	out, _ := c.runTurnResult(model, messages, c.st)
	return out
}

func (c *SessionController) runTurnResult(model string, messages []Message, st *SessionStore) ([]Message, error) {
	return runTurnResult(c.baseURL, model, c.sb, st, messages)
}

// runTurnWithStore is the isolation seam for distilled context. The wire
// transcript must never be appended to the canonical session store.
func (c *SessionController) runTurnWithStore(model string, messages []Message, st *SessionStore) []Message {
	out, _ := c.runTurnResult(model, messages, st)
	return out
}

func (c *SessionController) runVerify(model string, messages []Message, modifiedBefore int) []Message {
	out, _ := c.runVerifyResult(model, messages, c.st, modifiedBefore)
	return out
}

func (c *SessionController) runVerifyWithStore(model string, messages []Message, st *SessionStore, modifiedBefore int) []Message {
	out, _ := c.runVerifyResult(model, messages, st, modifiedBefore)
	return out
}

func (c *SessionController) runVerifyResult(model string, messages []Message, st *SessionStore, modifiedBefore int) ([]Message, error) {
	if verifyCommand == "" || c.sb.ModifiedCount() == modifiedBefore {
		return messages, nil
	}
	return runVerifyLoopResult(c.baseURL, model, c.sb, st, messages, modifiedBefore)
}

// RunShell executes a user shell escape and adds its output to context.
func (c *SessionController) RunShell(command string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if strings.TrimSpace(command) == "" {
		return TurnResult{Handled: true}
	}
	out, code, err := ExecShell(command, c.sb.Root, true)
	if RuntimeStopped() {
		c.setExitCode(1)
		return TurnResult{Handled: true, Output: out, ExitCode: code, Err: context.Canceled}
	}
	detail := "exit " + strconv.Itoa(code)
	if err != nil {
		detail = core.LogSafe(err.Error())
	}
	core.EmitLine(Tail(out, 4096))
	c.Append(Message{
		Role:    "user",
		Content: fmt.Sprintf("[shell] $ %s (%s)\n%s", command, detail, Tail(out, 8192)),
		Origin:  core.OriginHarness,
	})
	c.Persist()
	core.EmitStatusC(cDim, fmt.Sprintf("  (%s — output added to context)", detail))
	return TurnResult{Messages: c.Snapshot(), Handled: true, Output: out, ExitCode: code, Err: err}
}

// AttachFile reads a file under the sandbox root and adds it to context.
func (c *SessionController) AttachFile(path string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	abs, err := core.ConfinePath(c.sb.Root, path)
	if err != nil {
		core.EmitError("  @ " + err.Error())
		return TurnResult{Handled: true, Err: err}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		core.EmitError("  @ cannot read " + path + ": " + err.Error())
		return TurnResult{Handled: true, Err: err}
	}
	c.Append(Message{
		Role:    "user",
		Content: "[attached " + path + "]\n" + string(data),
	})
	c.Persist()
	core.EmitLine("  @ attached " + path + " (" + strconv.Itoa(len(data)) + " bytes)")
	return TurnResult{Messages: c.Snapshot(), Handled: true}
}

// RunCommand runs a shared command. Read-only commands and common stateful
// commands are controller-owned. Terminal-only commands return handled=false.
func (c *SessionController) RunCommand(command string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if out, handled := RunInfoCommand(command, c.baseURL, c.Model(), c.Snapshot(), c.st); handled {
		core.EmitLine(out)
		return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
	}
	fields := strings.Fields(strings.TrimSpace(command))
	if len(fields) == 0 {
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	}
	switch fields[0] {
	case "/verify":
		return c.verifyLocked()
	case "/model":
		if len(fields) == 1 {
			out := fmt.Sprintf("current model: %s", c.Model())
			core.EmitStatus(out)
			return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
		}
		c.SetModel(fields[1])
		out := "switched to model: " + fields[1]
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
	case "/compact":
		messages := Compact(c.baseURL, auxModelFor(), c.Snapshot(), c.st)
		c.Replace(messages)
		c.Persist()
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	case "/plan":
		task := strings.TrimSpace(strings.TrimPrefix(command, "/plan"))
		if task == "" {
			out := "usage: /plan <task> — explores read-only, proposes a plan, executes on your approval"
			core.EmitStatus(out)
			return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
		}
		return c.runPlanLocked(task)
	case "/init":
		return c.runPromptLocked(initPrompt, initPrompt)
	case "/copy":
		handleCopy(c.Snapshot())
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	case "/effort":
		if len(fields) == 1 {
			out := renderEffort()
			core.EmitStatus(out)
			return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
		}
		arg := strings.TrimSpace(strings.TrimPrefix(command, "/effort"))
		switch arg {
		case "off":
			reasoningEffort = ""
			core.EmitStatus("reasoning_effort no longer sent — server default applies")
		case "low", "medium", "high":
			reasoningEffort = arg
			core.EmitStatus("reasoning effort → " + core.LogSafe(arg) + " (takes effect next request)")
		default:
			core.EmitStatus("usage: /effort [low|medium|high|off]")
		}
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	case "/ctx":
		arg := strings.TrimSpace(strings.TrimPrefix(command, "/ctx"))
		switch arg {
		case "":
			mode := "v1 (full transcript, cache-friendly)"
			if contextV2 {
				mode = "v2 (distilled per turn — experimental)"
			}
			core.EmitStatus("context mode: " + mode + " — /ctx v1 | /ctx v2")
		case "v2":
			contextV2 = true
			core.EmitStatus("context v2 ON — each turn sends a distilled context; watch /stats TTFB for the reprocess cost")
		case "v1":
			contextV2 = false
			core.EmitStatus("context v1 — full transcript resumes next turn")
		default:
			core.EmitStatus("usage: /ctx [v1|v2]")
		}
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	case "/resume":
		path := ""
		var err error
		if len(fields) == 1 {
			out := "usage: /resume <name> — /sessions lists saved sessions"
			core.EmitStatus(out)
			return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
		}
		path, err = c.st.resolveSession(fields[1])
		if err != nil {
			core.EmitError("resume: " + core.LogSafe(err.Error()))
			return TurnResult{Handled: true, Err: err, Messages: c.Snapshot()}
		}
		hist, err := loadSession(path, resumeTail)
		if err != nil {
			core.EmitError("resume: " + core.LogSafe(err.Error()))
			return TurnResult{Handled: true, Err: err, Messages: c.Snapshot()}
		}
		c.mu.Lock()
		c.messages = append(c.messages, hist...)
		c.mu.Unlock()
		c.Persist()
		out := fmt.Sprintf("pulled %d messages from %s into this session", len(hist), filepathBase(path))
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
	case "/fork":
		name, err := c.st.Fork(c.Snapshot())
		if err != nil {
			core.EmitError("fork: " + core.LogSafe(err.Error()))
			return TurnResult{Handled: true, Err: err, Messages: c.Snapshot()}
		}
		out := fmt.Sprintf("forked — now writing to %s; the original session is frozen (return to it with /resume)", core.LogSafe(name))
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out, Messages: c.Snapshot()}
	}
	return TurnResult{Handled: false, Messages: c.Snapshot()}
}

func filepathBase(path string) string {
	if i := strings.LastIndexAny(path, `/\\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// Verify runs the configured verification command directly.
func (c *SessionController) Verify() TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.verifyLocked()
}

func (c *SessionController) verifyLocked() TurnResult {
	if verifyCommand == "" {
		out := `no verify command configured — set "verify_command" in ~/.agent/config.json`
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out}
	}
	out, code, err := ExecShell(verifyCommand, c.sb.Root, true)
	switch {
	case err != nil:
		core.EmitError(fmt.Sprintf("verify error: %v\n%s", err, Tail(out, 4096)))
	case code == 0:
		core.EmitStatusC(cGreen, "  ✓ verify passed")
	default:
		core.EmitError(fmt.Sprintf("%s\n%s", tint(cRed, fmt.Sprintf("  ✗ verify failed (exit %d)", code)), Tail(out, 4096)))
	}
	return TurnResult{Handled: true, Output: out, ExitCode: code, Err: err}
}

func (c *SessionController) isStopped() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stopped
}

// Shutdown cancels in-flight work and persists once, on the owner path.
// Cancellation sets the exit status even when the frontend initiated the
// stop (for example, the user pressed Ctrl+C in the TUI).
func (c *SessionController) Shutdown() {
	wasStopped := RuntimeStopped()
	CancelRuntime()
	c.shutdownMu.Lock()
	defer c.shutdownMu.Unlock()
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		if wasStopped {
			c.setExitCode(1)
		}
		return
	}
	c.stopped = true
	if wasStopped {
		c.exitCode = 1
	}
	c.mu.Unlock()
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.Persist()
}
