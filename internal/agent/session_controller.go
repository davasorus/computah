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
	"errors"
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

type retryTurn struct {
	valid            bool
	text             string
	checkpointPrompt string
	source           InputSource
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
	retry    retryTurn
	cp       checkpointState

	turnObserver func()
}

// NewSessionController creates a controller with a defensive copy of the
// initial transcript.
func NewSessionController(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	if sb == nil {
		sb = &Sandbox{}
	}
	sb.SetBackupStore(st)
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

// PersistMessage appends one message to the canonical transcript and persists
// it immediately. This preserves the prompt before the model request starts.
func (c *SessionController) PersistMessage(m Message) {
	if c.st == nil {
		return
	}
	c.mu.Lock()
	c.messages = append(c.messages, m)
	messages := append([]Message(nil), c.messages...)
	c.mu.Unlock()
	c.st.Append(messages)
}

// Checkpoint records the tree before a prompt turn.
func (c *SessionController) Checkpoint(prompt string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	takeCheckpointInto(&c.cp, c.sb.Root, prompt)
}

// Checkpoints returns a snapshot of this session's checkpoint history.
func (c *SessionController) Checkpoints() []checkpoint {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return checkpointList(&c.cp)
}

// RestoreCheckpoint restores tracked files to the state before a turn.
func (c *SessionController) RestoreCheckpoint(root string, turn int) bool {
	c.mu.RLock()
	if turn < 1 || turn > len(c.cp.items) {
		c.mu.RUnlock()
		return false
	}
	cp := c.cp.items[turn-1]
	c.mu.RUnlock()
	restoreCheckpoint(root, cp)
	return true
}

// ClearCheckpoints marks the current committed tree as the new baseline.
func (c *SessionController) ClearCheckpoints() {
	c.mu.Lock()
	clearCheckpointState(&c.cp)
	c.mu.Unlock()
}

// Rewind runs the interactive checkpoint picker for this session. The
// package-level handler is retained for compatibility tests only.
func (c *SessionController) Rewind(root string) {
	rewindFromCheckpoints(root, c.Checkpoints())
}

// Commit runs the interactive commit flow and clears this session's
// checkpoints after a successful commit.
func (c *SessionController) Commit(root string) {
	commitAndResetCheckpoints(root, c.sb.ModifiedFiles(), c.ClearCheckpoints)
}

// SetCheckpointsOff applies the process-level no_checkpoints setting.
func (c *SessionController) SetCheckpointsOff(off bool) {
	setRuntimeCheckpointsOff(off)
}

// Submit executes a keyboard-sourced input line. Use SubmitInput when the
// frontend can distinguish a paste or browser payload from typed input.
// Prompt turns receive the full lifecycle. Shell, file, and info operations
// use the same canonical message list and persistence path.
func (c *SessionController) Submit(input string) TurnResult {
	return c.SubmitInput(input, InputFromKeyboard)
}

// SubmitInput routes one input with its actual origin. Terminal keyboard
// submissions may invoke shell/file/commands; pasted and browser submissions
// are literal prompts.
func (c *SessionController) SubmitInput(input string, source InputSource) TurnResult {
	kind, arg := ClassifySubmission(input, source)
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
		return c.runPromptFrom(arg, source)
	}
}

// beginBusy marks one controller operation as active. Busy is owned by the
// controller because nested model calls (subtasks, verify, compact) run
// inside the same operation; the frontend must not see idle until the
// complete operation ends.
func (c *SessionController) beginBusy() func() {
	emitBusy(true)
	var once sync.Once
	return func() { once.Do(func() { emitBusy(false) }) }
}

// RunPrompt executes a full model turn with the shared lifecycle.
func (c *SessionController) RunPrompt(text string) TurnResult {
	return c.runPromptFrom(text, InputFromKeyboard)
}

func (c *SessionController) runPromptFrom(text string, source InputSource) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	return c.runPromptLocked(text, text, source)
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
	defer c.beginBusy()()
	ctx, stop := withTurnInterrupt(RuntimeContext())
	defer stop()
	c.Checkpoint("plan: " + task)
	turnStart := time.Now()
	modifiedBefore := c.sb.MutationSeq()
	messages, turnErr := runPlanContextTurnResult(ctx, c.baseURL, planModelFor(c.Model()), c.Model(), c.sb, c.st, c.Snapshot(), task)
	c.Replace(messages)
	c.Persist()
	if turnErr == nil && ctx.Err() == nil {
		messages, turnErr = c.runVerifyResultContext(ctx, c.Model(), messages, c.st, modifiedBefore)
	}
	c.Replace(messages)
	c.Persist()
	if turnErr != nil {
		c.setExitCode(1)
		return TurnResult{Messages: c.Snapshot(), Handled: true, Err: turnErr}
	}
	notifyTurnDone(time.Since(turnStart))
	checkBudget()
	c.runPostTurnHook(ctx)
	c.autoCompact(ctx)
	if fn := c.observer(); fn != nil {
		fn()
	}
	return TurnResult{Messages: c.Snapshot(), Handled: true, Err: c.stopErr()}
}

func (c *SessionController) runPostTurnHook(ctx context.Context) {
	out, ok := runHookContext(ctx, "post_turn", nil)
	if !ok {
		core.EmitStatusC(cYellow, "  (post_turn hook failed)\n"+tail(out, 1024))
	} else if strings.TrimSpace(out) != "" {
		core.EmitStatusC(cDim, strings.TrimRight(out, "\n"))
	}
}

// RetryLastTurn re-runs the last failed prompt. The failed turn's user
// message stays in the canonical transcript, so retry requests the next
// model response rather than appending a duplicate user message.
func (c *SessionController) RetryLastTurn() TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	c.mu.RLock()
	retry := c.retry
	c.mu.RUnlock()
	if !retry.valid {
		return TurnResult{Handled: true, Err: ErrNoTurnToRetry}
	}
	return c.runPromptAttempt(retry.text, retry.checkpointPrompt, retry.source, true)
}

// CanRetry reports whether the last failed prompt can be retried without
// duplicating the user message or checkpoint.
func (c *SessionController) CanRetry() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.retry.valid
}

// ErrNoTurnToRetry is returned when retry is requested without a failed
// prompt to resume.
var ErrNoTurnToRetry = errors.New("no failed turn to retry")

// runPromptLocked executes one prompt turn. Keyboard prompts may expand
// @file references; pasted and browser submissions are literal text and
// must never read files or otherwise change meaning based on their prefix.
func (c *SessionController) runPromptLocked(text, checkpointPrompt string, source InputSource) TurnResult {
	return c.runPromptAttempt(text, checkpointPrompt, source, false)
}

// runPromptAttempt executes one prompt lifecycle. A retry reuses the failed
// turn's saved user message, so it must not append the user text or create
// another checkpoint. The explicit retry flag is important: a user may
// deliberately re-type the same prompt, and that is a new turn, not a retry.
func (c *SessionController) runPromptAttempt(text, checkpointPrompt string, source InputSource, retry bool) TurnResult {
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	defer c.beginBusy()()
	ctx, stop := withTurnInterrupt(RuntimeContext())
	defer stop()

	expanded := text
	var attached []string
	if source == InputFromKeyboard && !retry {
		expanded, attached = expandFileRefs(text, c.sb.Root)
	}
	if !retry && len(attached) > 0 {
		core.EmitStatusC(cDim, "  (attached: "+strings.Join(attached, ", ")+")")
	}
	if !retry {
		c.Checkpoint(checkpointPrompt)
	}
	turnStart := time.Now()
	modifiedBefore := c.sb.MutationSeq()
	model := c.turnModel(text)

	if !retry {
		c.mu.Lock()
		c.messages = append(c.messages, userMessage(expanded))
		c.mu.Unlock()
		c.Persist()
		core.EmitUser(expanded)
	}

	messages := c.Snapshot()
	messages, turnErr := c.runTurnResultContext(ctx, model, messages, c.st)
	c.Replace(messages)
	c.Persist() // autosave every turn — crashes lose nothing
	if turnErr == nil && ctx.Err() == nil {
		messages, turnErr = c.runVerifyResultContext(ctx, model, messages, c.st, modifiedBefore)
	}
	c.Replace(messages)
	c.Persist()

	if turnErr != nil {
		c.mu.Lock()
		c.retry = retryTurn{
			valid:            true,
			text:             text,
			checkpointPrompt: checkpointPrompt,
			source:           source,
		}
		c.mu.Unlock()
		c.setExitCode(1)
		return TurnResult{Messages: c.Snapshot(), Handled: true, Err: turnErr}
	}
	if ctx.Err() != nil {
		// A user interrupt ends the turn without a retryable failure. Runtime
		// shutdown still returns the cancellation below.
		if RuntimeStopped() {
			c.setExitCode(1)
			return TurnResult{Messages: c.Snapshot(), Handled: true, Err: context.Canceled}
		}
		return TurnResult{Messages: c.Snapshot(), Handled: true}
	}

	c.mu.Lock()
	c.retry.valid = false
	c.mu.Unlock()
	notifyTurnDone(time.Since(turnStart))
	checkBudget()
	c.runPostTurnHook(ctx)
	c.autoCompact(ctx)
	if fn := c.observer(); fn != nil {
		fn()
	}
	return TurnResult{Messages: c.Snapshot(), Handled: true, Err: c.stopErr()}
}

// stopErr returns a cancellation error when the runtime is shutting down.
// A turn that completed normally during runtime shutdown must not be reported
// as a failed turn. This keeps the CLI exit status meaningful while still
// allowing the caller to observe the shutdown signal.
func (c *SessionController) stopErr() error {
	if RuntimeStopped() {
		c.setExitCode(1)
		return context.Canceled
	}
	return nil
}

// autoCompact applies the configured soft context budget after a successful
// turn. Compact keeps the canonical transcript unchanged when the summary is
// unusable, so a failed housekeeping call cannot erase the session.
func (c *SessionController) autoCompact(ctx context.Context) {
	if c.st == nil || autoCompactTokens <= 0 || ctx.Err() != nil {
		return
	}
	messages := c.Snapshot()
	if len(messages) <= 1 || estimateTokens(messages) <= autoCompactTokens {
		return
	}
	fresh := Compact(c.baseURL, auxModelFor(), messages, c.st)
	c.Replace(fresh)
	c.Persist()
}

func (c *SessionController) turnModel(input string) string {
	return modelForTurnWith(c.Model(), input)
}

// planModelFor resolves the model for plan exploration from the controller's
// base model without consulting mutable plan-mode state.
func planModelFor(base string) string {
	return modelForTurnPolicy(turnPolicy{plan: true}, base, "")
}

// runTurnResult is the isolation seam for distilled context. The wire
// transcript must never be appended to the canonical session store.
func (c *SessionController) runTurnResult(model string, messages []Message, st *SessionStore) ([]Message, error) {
	return c.runTurnResultContext(RuntimeContext(), model, messages, st)
}

func (c *SessionController) runTurnResultContext(ctx context.Context, model string, messages []Message, st *SessionStore) ([]Message, error) {
	return runTurnContextResultWithPolicy(ctx, c.baseURL, model, c.sb, st, messages, turnPolicy{})
}

func (c *SessionController) runVerifyResult(model string, messages []Message, st *SessionStore, modifiedBefore int) ([]Message, error) {
	return c.runVerifyResultContext(RuntimeContext(), model, messages, st, modifiedBefore)
}

func (c *SessionController) runVerifyResultContext(ctx context.Context, model string, messages []Message, st *SessionStore, modifiedBefore int) ([]Message, error) {
	if runtimeVerifyCommand() == "" || c.sb.MutationSeq() == modifiedBefore {
		return messages, nil
	}
	return runVerifyContextLoopResult(ctx, c.baseURL, model, c.sb, st, messages, modifiedBefore)
}

// RunShell executes a user shell escape and adds its output to context.
func (c *SessionController) RunShell(command string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if strings.TrimSpace(command) == "" {
		return TurnResult{Handled: true}
	}
	ctx, stop := withTurnInterrupt(RuntimeContext())
	defer stop()
	out, code, err := ExecShellContext(ctx, command, c.sb.Root, true)
	if ctx.Err() != nil {
		if RuntimeStopped() {
			c.setExitCode(1)
		}
		return TurnResult{Handled: true, Output: out, ExitCode: code, Err: context.Canceled}
	}
	detail := "exit " + strconv.Itoa(code)
	if err != nil {
		detail = core.LogSafe(err.Error())
	}
	// ExecShell already streamed the human-visible preview to the terminal.
	// Keep the model's context bounded, but do not print the tail a second
	// time: repeating it after the streamed block produced duplicate,
	// differently-wrapped output in the REPL.
	contextOut := Tail(out, 8192)
	c.Append(Message{
		Role:    "user",
		Content: fmt.Sprintf("[shell] $ %s (%s)\n%s", command, detail, contextOut),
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
		return c.runPromptLocked(initPrompt, initPrompt, InputFromKeyboard)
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
			setRuntimeEfforts("", "")
			core.EmitStatus("reasoning_effort no longer sent — server default applies")
		case "low", "medium", "high":
			_, plan := runtimeEfforts()
			setRuntimeEfforts(arg, plan)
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
			if runtimeContextV2() {
				mode = "v2 (distilled per turn, default)"
			}
			core.EmitStatus("context mode: " + mode + " — /ctx v1 | /ctx v2")
		case "v2":
			setRuntimeContextV2(true)
			core.EmitStatus("context v2 ON — each turn sends a distilled context; watch /stats TTFB for the reprocess cost")
		case "v1":
			setRuntimeContextV2(false)
			core.EmitStatus("context v1 — full transcript resumes next turn")
		default:
			core.EmitStatus("usage: /ctx [v1|v2]")
		}
		return TurnResult{Handled: true, Messages: c.Snapshot()}
	case "/resume":
		path := ""
		var err error
		if len(fields) == 1 {
			path, err = c.st.pickSession()
			if err != nil {
				core.EmitError("resume: " + core.LogSafe(err.Error()))
				return TurnResult{Handled: true, Err: err, Messages: c.Snapshot()}
			}
		} else {
			path, err = c.st.resolveSession(fields[1])
		}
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
	verifyCmd := runtimeVerifyCommand()
	if verifyCmd == "" {
		out := `no verify command configured — set "verify_command" in ~/.agent/config.json`
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out}
	}
	ctx, stop := withTurnInterrupt(RuntimeContext())
	defer stop()
	out, code, err := ExecShellContext(ctx, verifyCmd, c.sb.Root, true)
	switch {
	case ctx.Err() != nil:
		core.EmitStatus("\n(verify interrupted — back to you)")
		return TurnResult{Handled: true, Output: out, ExitCode: code, Err: context.Canceled}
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
	if c.st != nil {
		c.st.Close()
	}
}
