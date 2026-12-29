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

	rt      *Runtime
	session *Session

	baseURL  string
	model    string
	messages []Message
	sb       *Sandbox
	st       *SessionStore

	// interactor answers interactive command questions. Nil means the
	// terminal reader, preserving the historical REPL behavior.
	interactor Interactor

	stopped  bool
	exitCode int
	retry    retryTurn
	cp       checkpointState

	// opCancel cancels the operation that currently owns opMu. It is
	// separate from runtime shutdown so a frontend can interrupt one turn
	// and keep the session alive. opSeq prevents a finishing operation from
	// clearing a newer operation's cancel function.
	opCancel context.CancelFunc
	opSeq    uint64

	turnObserver func()
}

// NewSessionController creates a controller with a defensive copy of the
// initial transcript. It uses the default process Runtime and a fresh
// session.
func NewSessionController(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	return NewSessionControllerWithRuntime(DefaultRuntime(), baseURL, model, sb, st, messages)
}

// NewSessionControllerWithRuntime creates a controller bound to one Runtime.
// Use it to run multiple isolated sessions in one process.
func NewSessionControllerWithRuntime(rt *Runtime, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	if rt == nil {
		rt = DefaultRuntime()
	}
	return newSessionControllerWithSession(rt, rt.NewSession(), baseURL, model, sb, st, messages)
}

// NewSessionControllerWithSession creates a controller with an explicit
// Session. Tests use it to verify session isolation.
func NewSessionControllerWithSession(rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	return newSessionControllerWithSession(rt, session, baseURL, model, sb, st, messages)
}

func newSessionControllerWithSession(rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) *SessionController {
	if sb == nil {
		sb = &Sandbox{}
	}
	sb.SetBackupStore(st)
	if rt == nil {
		rt = DefaultRuntime()
	}
	if session == nil {
		session = rt.NewSession()
	}
	if baseURL == "" {
		baseURL = rt.BaseURL()
	}
	if model == "" {
		model = rt.Model()
	}
	return &SessionController{
		rt:       rt,
		session:  session,
		baseURL:  baseURL,
		model:    model,
		sb:       sb,
		st:       st,
		messages: append([]Message(nil), messages...),
	}
}

// Runtime returns the process-scoped runtime for this controller.
func (c *SessionController) Runtime() *Runtime { return c.rt }

// Session returns the conversation-scoped state for this controller.
func (c *SessionController) Session() *Session { return c.session }

// SetSession attaches state created by Runtime.NewSession. It is primarily a
// test seam for constructing a controller with known session state.
func (c *SessionController) SetSession(s *Session) {
	c.mu.Lock()
	if s == nil {
		s = c.rt.NewSession()
	}
	c.session = s
	c.mu.Unlock()
}

// HandleCommandRequest reports whether a command is available in this
// controller's capability scope. Frontends use it to reject terminal-only
// commands without executing them.
func (c *SessionController) HandleCommandRequest(name string, cap Capability) bool {
	cmd, ok := LookupCommand(strings.TrimPrefix(name, "/"))
	return ok && cmd.Needs <= cap
}

// SetInteractor installs the frontend's question handler. Commands that
// require confirmation use it; a nil interactor restores terminal reads.
func (c *SessionController) SetInteractor(in Interactor) {
	c.mu.Lock()
	c.interactor = in
	c.mu.Unlock()
}

func (c *SessionController) interaction() Interactor {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.interactor == nil {
		return terminalInteractor{}
	}
	return c.interactor
}

// Interaction returns the frontend interactor installed on the controller.
func (c *SessionController) Interaction() Interactor { return c.interaction() }

// withOperationContext creates the context for one controller operation and
// registers its cancellation. Frontends call CancelOperation to interrupt the
// active turn, command, shell command, or verification without ending the
// process. The returned stop function must be called by the operation.
func (c *SessionController) withOperationContext() (context.Context, func()) {
	ctx, stop := withTurnInterrupt(RuntimeContext())
	c.mu.Lock()
	c.opSeq++
	seq := c.opSeq
	c.opCancel = stop
	c.mu.Unlock()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			c.mu.Lock()
			if c.opSeq == seq {
				c.opCancel = nil
			}
			c.mu.Unlock()
			stop()
		})
	}
}

// CancelOperation interrupts the active controller operation. It returns
// false when the controller is idle. Runtime shutdown is a separate action.
func (c *SessionController) CancelOperation() bool {
	c.mu.RLock()
	cancel := c.opCancel
	c.mu.RUnlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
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
	core.EmitState(CurrentDashboardState())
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
	c.takeCheckpointLocked(prompt)
}

func (c *SessionController) takeCheckpointLocked(prompt string) {
	if c.rt.CheckpointsOff() {
		return
	}
	takeCheckpointIntoWithPolicy(c.rt, &c.cp, c.sb.Root, prompt)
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
	c.rt.SetCheckpointsOff(off)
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
	return func() {
		once.Do(func() {
			emitBusy(false)
			core.EmitState(CurrentDashboardState())
		})
	}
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
	ctx, stop := c.withOperationContext()
	defer stop()
	c.Checkpoint("plan: " + task)
	turnStart := time.Now()
	modifiedBefore := c.sb.MutationSeq()
	messages, turnErr := runPlanContextTurnResultSession(ctx, c.rt, c.session, c.baseURL, c.planModelForRuntime(), c.Model(), c.sb, c.st, c.Snapshot(), task)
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
	c.session.checkBudget()
	c.runPostTurnHook(ctx)
	c.autoCompact(ctx)
	if fn := c.observer(); fn != nil {
		fn()
	}
	return TurnResult{Messages: c.Snapshot(), Handled: true, Err: c.stopErr()}
}

func (c *SessionController) runPostTurnHook(ctx context.Context) {
	out, ok := runHookContextForRuntime(ctx, c.rt, "post_turn", nil)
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
	return c.runPromptAttempt(retry.text, retry.checkpointPrompt, retry.source, true, turnPolicy{})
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
	return c.runPromptAttempt(text, checkpointPrompt, source, false, turnPolicy{})
}

// runPromptAttempt executes one prompt lifecycle. A retry reuses the failed
// turn's saved user message, so it must not append the user text or create
// another checkpoint. The explicit retry flag is important: a user may
// deliberately re-type the same prompt, and that is a new turn, not a retry.
// RunPromptWithPolicy executes a full turn with request-scoped limits and
// tool policy. One-shot callers use this to cap model requests without
// changing process-wide configuration.
func (c *SessionController) RunPromptWithPolicy(text string, policy turnPolicy) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	return c.runPromptAttempt(text, text, InputFromKeyboard, false, policy)
}

func (c *SessionController) runPromptAttempt(text, checkpointPrompt string, source InputSource, retry bool, policy turnPolicy) TurnResult {
	if c.isStopped() {
		return TurnResult{Handled: true, Err: context.Canceled}
	}
	defer c.beginBusy()()
	ctx, stop := c.withOperationContext()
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
	messages, turnErr := c.runTurnResultPolicyContext(ctx, model, messages, c.st, policy)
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
			valid:            !errors.Is(turnErr, errMaxModelTurns),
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
	c.session.checkBudget()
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
	fresh := CompactForSession(ctx, c.rt, c.session, c.baseURL, c.rt.AuxModel(), messages, c.st)
	c.Replace(fresh)
	c.Persist()
}

func (c *SessionController) turnModel(input string) string {
	return c.rt.ModelForTurn(turnPolicy{}, c.Model(), input)
}

// planModelForRuntime resolves the plan model for a controller's runtime.
func (c *SessionController) planModelForRuntime() string {
	return c.rt.ModelForTurn(turnPolicy{plan: true}, c.Model(), "")
}

func (c *SessionController) runTurnResultPolicyContext(ctx context.Context, model string, messages []Message, st *SessionStore, policy turnPolicy) ([]Message, error) {
	return runTurnContextResultWithPolicySession(ctx, c.rt, c.session, c.baseURL, model, c.sb, st, messages, policy)
}

func (c *SessionController) runVerifyResultContext(ctx context.Context, model string, messages []Message, st *SessionStore, modifiedBefore int) ([]Message, error) {
	if c.rt.VerifyCommand() == "" || c.sb.MutationSeq() == modifiedBefore {
		return messages, nil
	}
	return runVerifyContextLoopResultSession(ctx, c.rt, c.session, c.baseURL, model, c.sb, st, messages, modifiedBefore)
}

// RunShell executes a user shell escape and adds its output to context.
func (c *SessionController) RunShell(command string) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if strings.TrimSpace(command) == "" {
		return TurnResult{Handled: true}
	}
	ctx, stop := c.withOperationContext()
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
// RunCommand runs a shared command through the registry. The controller's
// interactor answers questions for the active frontend (REPL, TUI, browser,
// or a test double). Commands that are not registered return handled=false.
func (c *SessionController) RunCommand(command string) TurnResult {
	return c.runCommandWithCapability(c.interaction(), command, CapTerminal)
}

// RunCommandWith runs a command through a supplied interactor for one call.
func (c *SessionController) RunCommandWith(in Interactor, command string) TurnResult {
	return c.runCommandWithCapability(in, command, CapTerminal)
}

// RunCommandCapability runs a command with the frontend's capability. A
// command that needs a real terminal is refused when cap is lower.
func (c *SessionController) RunCommandCapability(in Interactor, command string, cap Capability) TurnResult {
	return c.runCommandWithCapability(in, command, cap)
}

func (c *SessionController) runCommandWithCapability(in Interactor, command string, cap Capability) TurnResult {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	name, _ := splitCommand(command)
	if cmd, ok := LookupCommand(name); ok && cmd.Needs > cap {
		return TurnResult{Handled: true, Output: "/" + name + " is not available in this frontend", Err: fmt.Errorf("command requires a terminal"), Messages: c.Snapshot()}
	}
	ctx, stop := c.withOperationContext()
	defer stop()
	out, handled, err := DispatchCommand(ctx, c, in, command)
	if !handled {
		return TurnResult{Handled: false, Messages: c.Snapshot()}
	}
	if out != "" {
		core.EmitLine(out)
	}
	return TurnResult{Handled: true, Output: out, Messages: c.Snapshot(), Err: err}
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
	verifyCmd := c.rt.VerifyCommand()
	if verifyCmd == "" {
		out := `no verify command configured — set "verify_command" in ~/.agent/config.json`
		core.EmitStatus(out)
		return TurnResult{Handled: true, Output: out}
	}
	ctx, stop := c.withOperationContext()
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

// Busy reports whether an operation currently owns the controller. The
// dashboard uses it for the state snapshot on connect (WEB-3).
func (c *SessionController) Busy() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.opCancel != nil
}

// StartNewSession starts a fresh transcript while preserving the system
// prompt. The browser control endpoint uses it in headless mode (WEB-5).
func (c *SessionController) StartNewSession() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	var system []Message
	if len(c.messages) > 0 && c.messages[0].Role == "system" {
		system = append(system, c.messages[0])
	}
	c.messages = system
	c.retry = retryTurn{}
	c.mu.Unlock()

	if c.st != nil {
		c.st.Rotate()
	}
	c.Persist()
	core.EmitStatus("started a new session")
	core.EmitState(CurrentDashboardState())
	return nil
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
