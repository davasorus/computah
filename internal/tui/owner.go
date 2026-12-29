package tui

import (
	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// tuiOwner is a thin adapter over the shared SessionController. The
// controller owns canonical messages, serializes operations, and runs the
// complete turn lifecycle. The TUI only supplies input and renders events.
type tuiOwner struct {
	ctrl  *agent.SessionController
	root  string
	model string
}

func newTUIOwner(baseURL, model string, sb *agent.Sandbox, st *agent.SessionStore, messages []core.Message) *tuiOwner {
	return &tuiOwner{ctrl: agent.NewSessionController(baseURL, model, sb, st, messages), root: sb.Root, model: model}
}

// publishActive exposes the controller to the dashboard while the TUI owns
// the terminal. The dashboard is read-only except for dedicated control
// endpoints, so one controller can serve both surfaces.
func (o *tuiOwner) publishActive() {
	agent.SetActiveController(o.ctrl)
}

func (o *tuiOwner) clearActive() {
	agent.SetActiveController(nil)
}

func (o *tuiOwner) snapshot() []core.Message {
	return o.ctrl.Snapshot()
}

func (o *tuiOwner) append(message core.Message) {
	o.ctrl.Append(message)
}

func (o *tuiOwner) persist() {
	o.ctrl.Persist()
}

func (o *tuiOwner) runPrompt(text string) error {
	return o.runPromptFrom(text, agent.InputFromKeyboard)
}

func (o *tuiOwner) runPromptFrom(text string, source agent.InputSource) error {
	result := o.ctrl.SubmitInput(text, source)
	if !result.Handled {
		core.EmitStatus("  " + text + " — this input was not handled")
		return nil
	}
	return result.Err
}

// retryLastTurn re-runs the controller's saved failed prompt. The controller
// keeps that prompt's user message and checkpoint, so retry does not duplicate
// either one in the transcript.
func (o *tuiOwner) retryLastTurn() error {
	return o.ctrl.RetryLastTurn().Err
}

func (o *tuiOwner) canRetry() bool {
	return o.ctrl.CanRetry()
}

func (o *tuiOwner) runShell(command string) {
	o.ctrl.RunShell(command)
}

func (o *tuiOwner) attachFile(path string) {
	o.ctrl.AttachFile(path)
}

func (o *tuiOwner) runCommand(command string) error {
	result := o.ctrl.RunCommandCapability(o.ctrl.Interaction(), command, agent.CapNone)
	if !result.Handled {
		core.EmitStatus("  " + command + " — this command is not available in the TUI")
		return nil
	}
	return result.Err
}

// cancelOperation interrupts the active turn, shell command, or slash command
// without shutting down the session. The caller decides whether a second
// interrupt within the exit window should terminate the TUI.
func (o *tuiOwner) cancelOperation() bool {
	return o.ctrl.CancelOperation()
}

// shutdown waits for an in-flight operation to observe cancellation, then
// persists the final canonical message list on the owner path. It is safe to
// call more than once.
func (o *tuiOwner) shutdown() {
	o.ctrl.Shutdown()
}
