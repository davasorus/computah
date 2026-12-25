// TUI — a full-screen terminal interface (Charm bubbletea/bubbles/lipgloss).
//
// Step 3 of the front-end plan. Like the dashboard, the TUI is an event-bus
// subscriber; unlike the dashboard, it also OWNS the terminal, so when -tui
// is active the stdout subscriber is silenced (agent.SilenceStdout(true)) to
// avoid fighting the render loop.
//
// Architecture note: bubbletea runs its own event loop and owns stdin, which
// is incompatible with the blocking readInput()/runTurn() REPL loop. So the
// TUI is a SEPARATE MODE selected by -tui: runTUI replaces the REPL loop
// entirely. A submitted prompt runs runTurn in a goroutine; bus events and
// turn completion flow back into the model as tea.Msgs via Program.Send.
//
// Known gaps (deliberate, to keep this shippable — see the plan):
//   - Input is a plain bubbles/textinput: no Tab-completion, history, !shell,
//     @file, or """ multi-line yet. The REPL keeps those; the TUI gets them
//     in a follow-up. Core loop (type prompt → watch panes stream) works.
//   - Slash commands aren't routed through the TUI yet (they run in the REPL).
package tui

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/md"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// --- messages piped from the bus / turn runner into the tea loop ---

type busMsg core.Event    // a bus event forwarded into the model
type turnDoneMsg struct{} // the current turn finished
type turnErrMsg struct{ err string }
type tickMsg struct{} // periodic rail refresh (todos/stats)
type resizeMsg struct {
	gen int
}
type browserPromptMsg struct{ text string }

// interactionRequestMsg asks the user a question from a command. The TUI
// renders it as a modal and sends the answer back on resp.
type interactionRequestMsg struct {
	kind    string // "text", "confirm", "choose"
	prompt  string
	options []string
	resp    chan interactionAnswer
}

type interactionAnswer struct {
	text string
	ok   bool
	idx  int
}

type approvalRequestMsg struct {
	id          string
	prompt      string
	tool        string
	allowAlways bool
	resp        chan agent.ApprovalDecision
}

type shutdownDoneMsg struct{}
type operationDoneMsg struct{ err string }

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// tuiModel is the bubbletea model.
type tuiModel struct {
	vp        viewport.Model
	input     textarea.Model
	width     int
	height    int
	lines     []string // rendered conversation lines (the transcript)
	todos     []agent.TodoItem
	thinking  string
	statusReq int
	busy      bool // a turn is running; input disabled
	stopping  bool // runtime cancellation started; wait for owner

	// submit callback: hands a prompt to the turn runner. Set by runTUI.
	submit func(string)

	// rich input state
	hist  *tuiHistory
	mlBuf []string // multi-line accumulation (active when mlOn)
	mlOn  bool
	// pasted is set when any part of the current composer value came from
	// a terminal paste. It makes the whole submission a literal prompt.
	// pasteRaw/pasteSnapshot preserve the exact bytes while the textarea
	// sanitizes tabs for display; the raw value is used if it is unedited.
	pasted        bool
	pasteRaw      string
	pasteSnapshot string
	// browserQueued holds dashboard submissions that arrive while a turn
	// is active. It is drained when the owner becomes idle.
	browserQueued []string
	onShell       func(string) // run a !shell command
	onFile        func(string) // attach an @file
	onCommand     func(string) // handle a /command

	// approval is non-nil while a tool waits for a Bubble Tea decision.
	approval *approvalRequestMsg
	// interaction is non-nil while a command waits for a user answer.
	interaction *interactionRequestMsg
	// owner serializes turns, shell, file, and command operations.
	owner *tuiOwner

	// pending resize is committed after a short debounce so a drag does not
	// re-render the whole transcript on every intermediate size.
	resizePending bool
	resizeGen     int
	sized         bool

	// blockCache avoids re-rendering unchanged transcript blocks during
	// high-frequency streaming updates. Keys are indexes into lines; the
	// signature detects content changes (assistant lines append in place).
	blockCache map[int]string
	blockSig   map[int]string
}

// styleForRole maps a canonical core.Role to the TUI's lipgloss style, so the
// TUI colors an event by the SAME semantic role the CLI and dashboard use.
// The concrete colors are the TUI's own (lipgloss palette); the mapping key
// is shared, so "dim" is dim everywhere and "error" is error everywhere.
func styleForRole(r core.Role) lipgloss.Style {
	switch r {
	case core.RoleError:
		return stErr
	case core.RoleStatus:
		return stStatus
	case core.RoleUser:
		return stUser
	case core.RoleAccent:
		return stTool
	case core.RoleDim:
		return stDim
	default:
		return lipgloss.NewStyle()
	}
}

// styles
var (
	stUser   = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	stTool   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	stErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	stStatus = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
	stDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	stBar    = lipgloss.NewStyle().Foreground(lipgloss.Color("7")).Background(lipgloss.Color("0"))
	stRail   = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
	stRailHd = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Bold(true)
)

func newTUIModel(submit func(string), messages []core.Message, _ *agent.SessionStore) *tuiModel {
	tia := textarea.New()
	tia.Placeholder = "message the agent…"
	tia.Prompt = "❯ "
	tia.ShowLineNumbers = false
	tia.EndOfBufferCharacter = 0
	tia.SetHeight(1)
	tia.MaxHeight = 8
	tia.Focus()
	vp := viewport.New(80, 20)
	m := &tuiModel{
		input: tia, vp: vp, submit: submit, hist: newTUIHistory(),
		blockCache: map[int]string{}, blockSig: map[int]string{},
	}
	m.loadTranscript(messages)
	return m
}

// loadTranscript renders the resumed canonical messages into the transcript.
// The TUI historically ignored this argument, so `-resume` restored model
// context but presented a blank screen — indistinguishable from a lost
// session. Only user-visible text is rendered; tool-call plumbing stays out
// of the transcript because live turns show tool events as they happen.
func (m *tuiModel) loadTranscript(messages []core.Message) {
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			continue
		case "user":
			text := strings.TrimSpace(msg.Content)
			if text == "" {
				continue
			}
			m.lines = append(m.lines, stUser.Render("❯ "+core.StripEscapes(text)))
		case "assistant":
			text := strings.TrimSpace(msg.Content)
			if text != "" {
				m.lines = append(m.lines, "\x00asst"+core.StripEscapes(text))
			}
			for _, call := range msg.ToolCalls {
				name := call.Function.Name
				if name == "" {
					continue
				}
				m.lines = append(m.lines, stTool.Render("⚙ "+name))
			}
		case "tool":
			// Tool output is intentionally omitted from the resumed view.
			// It is context for the model, not a clean conversational line.
		}
	}
	m.reflow()
}

func (m *tuiModel) Init() tea.Cmd { return tea.Batch(textarea.Blink, tickCmd()) }

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	pasteRaw := ""
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// First resize commits immediately so the initial frame is right.
		// Subsequent resize events are debounced: a terminal drag emits a
		// burst of sizes, and reflowing the full transcript for each one is
		// wasted work and visible flicker. New geometry is still applied
		// immediately so a View between events cannot use stale dimensions.
		if !m.sized {
			m.sized = true
			m.applySize()
			return m, nil
		}
		m.resizeGen++
		m.resizePending = true
		m.applySize()
		gen := m.resizeGen
		return m, tea.Tick(60*time.Millisecond, func(time.Time) tea.Msg { return resizeMsg{gen: gen} })
	case resizeMsg:
		if msg.gen != m.resizeGen {
			return m, nil // superseded by a newer resize
		}
		m.resizePending = false
		m.applySize()
		return m, nil
	case tea.KeyMsg:
		// Guard: if submit is nil the model is not fully initialized.
		if m.submit == nil {
			break
		}
		if m.stopping {
			switch msg.String() {
			case "ctrl+c", "ctrl+d":
				return m, tea.Quit
			default:
				return m, nil
			}
		}
		if m.interaction != nil {
			req := m.interaction
			switch req.kind {
			case "confirm":
				if msg.Paste {
					return m, nil
				}
				switch msg.String() {
				case "y":
					m.resolveInteraction(interactionAnswer{ok: true})
					return m, nil
				case "n", "esc", "ctrl+c", "ctrl+d":
					m.resolveInteraction(interactionAnswer{})
					return m, nil
				default:
					return m, nil
				}
			case "choose", "text":
				if msg.String() == "enter" {
					text := strings.TrimSpace(m.input.Value())
					m.input.Reset()
					m.applySize()
					if text == "" {
						m.resolveInteraction(interactionAnswer{})
						return m, nil
					}
					ans := interactionAnswer{text: text, ok: true}
					if req.kind == "choose" {
						n := 0
						if _, err := fmt.Sscanf(text, "%d", &n); err != nil || n < 1 || n > len(req.options) {
							m.appendLine(stErr.Render("choose a number from the list"))
							return m, nil
						}
						ans.idx = n - 1
					}
					m.resolveInteraction(ans)
					return m, nil
				}
			}
		}
		if m.approval != nil {
			// A pasted "y" is data, never approval. Ignore paste while a
			// decision is pending.
			if msg.Paste {
				return m, nil
			}
			var d agent.ApprovalDecision
			switch msg.String() {
			case "y":
				d = agent.ApproveOnce
			case "a":
				if !m.approval.allowAlways {
					return m, nil
				}
				d = agent.ApproveAlways
			case "n", "esc":
				d = agent.ApproveDeny
			case "ctrl+c", "ctrl+d":
				d = agent.ApproveDeny
				m.resolveApproval(d)
				m.stopping = true
				agent.CancelRuntime()
				return m, nil
			default:
				return m, nil
			}
			m.resolveApproval(d)
			return m, nil
		}
		// Bracketed paste arrives as one KeyMsg with Paste=true. Let the
		// textarea insert the complete payload, including newlines. Do not
		// interpret it as keybindings or a command.
		if msg.Paste {
			m.pasted = true
			m.hist.resetRecall()
			pasteRaw = string(msg.Runes)
			break
		}
		switch msg.String() {
		case "ctrl+c", "ctrl+d":
			// Ask the owner to cancel and persist. Bubble Tea quits only
			// after the owner's operation has unwound.
			m.stopping = true
			agent.CancelRuntime()
			if m.owner == nil {
				return m, tea.Quit
			}
			return m, func() tea.Msg {
				m.owner.shutdown()
				return shutdownDoneMsg{}
			}
		case "up":
			m.input.SetValue(m.hist.up(m.input.Value()))
			m.input.CursorEnd()
			return m, nil
		case "down":
			m.input.SetValue(m.hist.down())
			m.input.CursorEnd()
			return m, nil
		case "tab":
			line, pos, ok := tuiComplete(m.input.Value(), m.input.LineInfo().ColumnOffset)
			if ok {
				m.input.SetValue(line)
				m.input.SetCursor(pos)
			}
			m.applySize()
			return m, nil
		case "shift+enter":
			// Explicit composer newline. Enter submits; shift+enter keeps
			// writing in the same message.
			m.input.InsertString("\n")
			m.applySize()
			return m, nil
		case "enter":
			if m.busy {
				break
			}
			raw := m.composerValue()
			m.hist.resetRecall()

			// Multi-line: a """ line toggles the buffer.
			if !m.pasted && isMultilineToggle(raw) {
				if m.mlOn {
					// close: submit the accumulated block as a prompt
					text := strings.Join(m.mlBuf, "\n")
					m.mlBuf, m.mlOn = nil, false
					m.input.Reset()
					m.input.Placeholder = "message the agent…"
					m.resetPasteState()
					m.applySize()
					if strings.TrimSpace(text) != "" {
						m.startPromptFrom(text, agent.InputFromMultiline)
					}
				} else {
					m.mlOn = true
					m.input.Reset()
					m.input.Placeholder = `multi-line — """ again to send`
					m.resetPasteState()
					m.applySize()
				}
				return m, nil
			}
			if m.mlOn {
				m.mlBuf = append(m.mlBuf, raw)
				m.input.Reset()
				m.resetPasteState()
				m.applySize()
				return m, nil
			}

			source := agent.InputFromKeyboard
			kind, arg := agent.ClassifyInput(raw)
			if m.pasted {
				source = agent.InputFromPaste
				kind, arg = agent.ClassifySubmission(raw, source)
			}
			m.input.Reset()
			m.resetPasteState()
			m.applySize()
			switch kind {
			case agent.InputBlank:
				// A bare Enter retries the saved failed turn. This mirrors the
				// CLI's Enter-to-retry and is the TUI's explicit recovery path
				// after a dropped stream or host suspend.
				if m.owner != nil && m.owner.canRetry() {
					m.beginRetry()
				}
			case agent.InputShell:
				m.hist.add(raw)
				if m.onShell != nil && m.beginOperation("running shell…") {
					m.appendLine(stDim.Render("  ! " + arg))
					go m.onShell(arg)
				}
			case agent.InputFile:
				m.hist.add(raw)
				if m.onFile != nil && m.beginOperation("attaching file…") {
					m.appendLine(stDim.Render("  @ " + arg))
					go m.onFile(arg)
				}
			case agent.InputCommand:
				m.hist.add(raw)
				if m.onCommand != nil && m.beginOperation("running command…") {
					m.appendLine(stStatus.Render(arg))
					go m.onCommand(arg)
				}
			case agent.InputPrompt:
				m.hist.add(raw)
				m.startPromptFrom(arg, source)
			}
			return m, nil
		default:
			m.hist.resetRecall() // any other edit ends recall
			m.applySize()
		}
	case busMsg:
		m.applyEvent(core.Event(msg))
	case approvalRequestMsg:
		m.approval = &msg
		m.thinking = "approval required"
		choices := "press y (once), n (deny)"
		if msg.allowAlways {
			choices = "press y (once), a (always), n (deny)"
		}
		m.appendLine(stStatus.Render("approval: " + core.StripEscapes(msg.tool) + " — " + choices))
		if msg.prompt != "" {
			safe := strings.ReplaceAll(core.StripEscapes(msg.prompt), "\n", " ↵ ")
			m.appendLine("\x00raw" + stDim.Render(ansi.Hardwrap("  "+safe, max(1, m.vp.Width), true)))
		}
	case interactionRequestMsg:
		m.interaction = &msg
		m.thinking = "answer required"
		m.input.Reset()
		m.applySize()
		m.appendLine(stStatus.Render(core.StripEscapes(msg.prompt)))
		if msg.kind == "confirm" {
			m.appendLine(stDim.Render("  press y to confirm, n to cancel"))
		} else if msg.kind == "choose" {
			for i, opt := range msg.options {
				m.appendLine(stDim.Render(fmt.Sprintf("  %d) %s", i+1, core.StripEscapes(opt))))
			}
			m.appendLine(stDim.Render("  type a number and press Enter"))
		} else {
			m.appendLine(stDim.Render("  type an answer and press Enter"))
		}
	case operationDoneMsg:
		m.busy = false
		m.thinking = ""
		m.clearBusyOverwrite()
		if msg.err != "" {
			m.appendLine(stErr.Render("error: " + msg.err))
		}
		if m.stopping {
			m.stopOwner()
			return m, tea.Quit
		}
		m.drainBrowserQueue()
		return m, nil
	case shutdownDoneMsg:
		m.busy = false
		m.thinking = ""
		return m, tea.Quit
	case turnDoneMsg:
		m.busy = false
		m.thinking = ""
		m.clearBusyOverwrite()
		m.drainBrowserQueue()
		return m, nil
	case turnErrMsg:
		m.busy = false
		m.thinking = ""
		m.clearBusyOverwrite()
		m.appendLine(stErr.Render("error: " + msg.err))
		if m.owner != nil && m.owner.canRetry() {
			m.appendLine(stStatus.Render("  press Enter to retry the saved turn, or type a new prompt"))
		}
		if m.stopping {
			m.stopOwner()
			return m, tea.Quit
		}
		m.drainBrowserQueue()
		return m, nil
	case tickMsg:
		// Pull current todos and stats into the model for the rail.
		m.todos = append(m.todos[:0], agent.Todos()...)
		m.statusReq = agent.Stats().Requests
		return m, tickCmd()
	case browserPromptMsg:
		if strings.TrimSpace(msg.text) == "" {
			return m, nil
		}
		if m.busy {
			m.browserQueued = append(m.browserQueued, msg.text)
			m.appendLine(stDim.Render("  (dashboard prompt queued)"))
			return m, nil
		}
		m.appendLine(stDim.Render("  (from dashboard)"))
		m.startBrowserPrompt(msg.text)
		return m, nil
	}
	wasInput := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	cmds = append(cmds, cmd)
	// External paste commands and pasted key messages may both update the
	// textarea without taking the Paste branch above.
	if pasteRaw != "" {
		// The textarea sanitizes tabs and other control characters. Preserve
		// the exact payload only when the paste creates the entire composer
		// value. If text was already present, the visible value is the safe
		// source of truth; replacing it with only the pasted bytes would
		// discard the user's existing text.
		if wasInput == "" {
			m.pasteRaw = pasteRaw
			m.pasteSnapshot = m.input.Value()
		} else {
			m.pasteRaw = ""
			m.pasteSnapshot = ""
		}
	}
	if m.input.Value() != wasInput {
		// Ordinary typing, deletion, and external paste commands can change
		// the wrapped row count just like a bracketed paste. Keep the composer
		// and transcript geometry in sync on every edit, not only paste events.
		m.applySize()
	}
	// Only forward explicit scroll keys to the viewport. Feeding it every
	// key (as before) let the viewport treat space/arrows/etc. as scroll
	// commands WHILE TYPING, jerking the transcript around. Typing keys go
	// to the input only; the viewport sees just paging/scroll keys.
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.String() {
		case "pgup", "pgdown", "home", "end":
			m.vp, cmd = m.vp.Update(msg)
			cmds = append(cmds, cmd)
		}
	} else {
		// Non-key messages (resize, mouse) still go to the viewport.
		m.vp, cmd = m.vp.Update(msg)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

// drainBrowserQueue starts the next dashboard prompt after the owner becomes
// idle. The caller starts it synchronously, so no command is needed.
func (m *tuiModel) drainBrowserQueue() {
	if len(m.browserQueued) == 0 || m.stopping {
		return
	}
	next := m.browserQueued[0]
	m.browserQueued = m.browserQueued[1:]
	m.appendLine(stDim.Render("  (from dashboard, queued)"))
	m.startBrowserPrompt(next)
}

// applyEvent turns a bus event into transcript lines / state.
func (m *tuiModel) applyEvent(e core.Event) {
	// Guard: if lines is nil the transcript has not been initialized.
	if m.lines == nil {
		m.lines = []string{}
	}
	// Model output, tool results, errors, and status text are untrusted
	// terminal input. Strip escape sequences before rendering; Bubble Tea
	// owns the screen and must not be driven by repository or model bytes.
	e.Text = core.StripEscapes(e.Text)
	e.Tool = core.StripEscapes(e.Tool)
	switch e.Kind {
	case core.EvAssistant:
		// Coalesce consecutive assistant lines into the tail.
		if n := len(m.lines); n > 0 && strings.HasPrefix(m.lines[n-1], "\x00asst") {
			m.lines[n-1] += "\n" + e.Text
		} else {
			m.lines = append(m.lines, "\x00asst"+e.Text)
		}
		m.reflow()
	case core.EvToolCall:
		suffix := ""
		if e.Meta != nil && e.Meta["inline"] == "1" {
			suffix = " [inline]"
		}
		st := core.StyleFor(core.EvToolCall)
		text := ""
		if e.Text != "" {
			text = "(" + e.Text + ")"
		}
		line := st.Pad() + st.Glyph + " " + e.Tool + text + suffix
		if m.width > 0 {
			line = wrapLine(line, max(1, m.width-1))
		}
		m.appendLine(styleForRole(st.Role).Render(line))
	case core.EvToolDone:
		if e.Text != "" {
			st := core.StyleFor(core.EvToolDone)
			m.appendLine(styleForRole(st.Role).Render(st.Pad() + st.Glyph + " " + e.Text))
		}
	case core.EvError:
		m.appendLine(stErr.Render(e.Text))
	case core.EvStatus:
		m.appendLine(stStatus.Render(e.Text))
	case core.EvLine:
		if e.Meta != nil && e.Meta["raw"] == "1" {
			// Pre-formatted diff — mark so reflow prints it verbatim (no
			// markdown, no wrap; it's already width-constrained).
			m.appendLine("\x00raw" + e.Text)
		} else if e.Color != "" {
			m.appendLine(tuiColor(e.Color, e.Text))
		} else {
			m.appendLine(e.Text)
		}
	case core.EvThinking:
		m.thinking = e.Text
		// header-only; transcript unchanged, no reflow (avoids flashing from
		// high-frequency thinking-token updates)
	case core.EvStats:
		// rail-only; nothing in the transcript changed
	case core.EvOverwrite:
		m.applyOverwrite(e)
	}
}

// overwriteMarker/cutOverwritePrefix implement in-place lines (EvOverwrite)
// in the transcript slice: a line tagged "\x00ow<key>\x00<rendered>" is
// found by key and REPLACED on the next update with the same key, instead of
// a new line being appended — the TUI equivalent of the terminal erasing and
// reprinting a spinner line in place.
func overwriteMarker(key string) string { return "\x00ow" + key + "\x00" }

func cutOverwritePrefix(l string) (string, bool) {
	if !strings.HasPrefix(l, "\x00ow") {
		return "", false
	}
	rest := l[len("\x00ow"):]
	i := strings.IndexByte(rest, 0)
	if i < 0 {
		return "", false
	}
	return rest[i+1:], true
}

// applyOverwrite finds the transcript line for e.Key (if any) and replaces
// it, or removes it on a clear. A key with no prior line and Meta["clear"]
// is simply a no-op.
func (m *tuiModel) applyOverwrite(e core.Event) {
	marker := overwriteMarker(e.Key)
	idx := -1
	for i, l := range m.lines {
		if strings.HasPrefix(l, marker) {
			idx = i
			break
		}
	}
	if e.Meta != nil && e.Meta["clear"] == "1" {
		if idx >= 0 {
			m.lines = append(m.lines[:idx], m.lines[idx+1:]...)
			m.reflow()
		}
		return
	}
	rendered := core.StripEscapes(e.Text)
	if e.Color != "" {
		rendered = tuiColor(e.Color, rendered)
	} else {
		rendered = stDim.Render(rendered)
	}
	line := marker + rendered
	if idx >= 0 {
		m.lines[idx] = line
	} else {
		m.lines = append(m.lines, line)
	}
	m.reflow()
}

// tuiColor styles a line with the same color hint the terminal uses, mapped
// to lipgloss. Keeps core.EvLine color hints consistent between REPL and TUI.
func tuiColor(code, text string) string {
	switch code {
	case core.ColorRed:
		return stErr.Render(text)
	case core.ColorGreen:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Render(text)
	case core.ColorYellow:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Render(text)
	case core.ColorCyan:
		return stTool.Render(text)
	case core.ColorDim:
		return stDim.Render(text)
	default:
		return text
	}
}

func (m *tuiModel) appendLine(s string) { m.lines = append(m.lines, s); m.reflow() }

func (m *tuiModel) stopOwner() {
	if m.owner != nil {
		m.owner.shutdown()
	}
}

// resolveApproval delivers a Bubble Tea decision to the waiting tool call.
// The response channel is buffered so a cancelled receiver cannot deadlock
// the UI update loop.
func (m *tuiModel) resolveApproval(d agent.ApprovalDecision) {
	if m.approval == nil {
		return
	}
	p := m.approval
	m.approval = nil
	m.thinking = "working…"
	select {
	case p.resp <- d:
	default:
	}
}

// resolveInteraction delivers a command answer to the waiting interactor.
func (m *tuiModel) resolveInteraction(ans interactionAnswer) {
	if m.interaction == nil {
		return
	}
	req := m.interaction
	m.interaction = nil
	m.thinking = "working…"
	select {
	case req.resp <- ans:
	default:
	}
}

// askInteraction is the TUI interactor callback. It sends a request to the
// Bubble Tea loop and waits for the answer.
func (m *tuiModel) askInteraction(req interactionRequestMsg) interactionAnswer {
	resp := make(chan interactionAnswer, 1)
	req.resp = resp
	turnSender(req)
	select {
	case ans := <-resp:
		return ans
	case <-agent.RuntimeDone():
		return interactionAnswer{}
	}
}

// beginOperation marks the model busy for a serialized owner operation. The
// Enter handler already rejects input while busy; this also protects the
// direct shell, file, and command paths from stale completion races.
func (m *tuiModel) beginOperation(label string) bool {
	if m.busy || m.stopping {
		return false
	}
	m.busy = true
	m.thinking = label
	return true
}

// startPromptFrom preserves the origin of browser input so leading command
// prefixes in browser text stay literal. Completion goes through turnDoneMsg
// or turnErrMsg; without that callback the owner never clears m.busy and the
// TUI appears frozen even though the model turn has ended.
func (m *tuiModel) startPromptFrom(text string, source agent.InputSource) {
	if strings.TrimSpace(text) == "" || m.stopping {
		return
	}
	m.appendLine(stUser.Render("❯ " + text))
	m.busy = true
	m.thinking = "thinking…"
	m.setBusyOverwrite("thinking…")
	if m.owner != nil {
		owner := m.owner
		send := m.sendTurnDone
		go func() {
			send(owner.runPromptFrom(text, source))
		}()
		return
	}
	// Test/standalone fallback. RunTUI always installs an owner, and in
	// that path the owner reports completion here. The legacy callback
	// reports through operationDoneMsg itself, so do not emit a second
	// completion after it returns.
	go m.submit(text)
}

// beginRetry reruns the controller's saved failed turn. It keeps the same
// busy/completion path as a fresh prompt, so a retry also recovers from a
// host suspend or a dropped model stream.
func (m *tuiModel) beginRetry() {
	if m.owner == nil || !m.owner.canRetry() {
		return
	}
	owner := m.owner
	send := m.sendTurnDone
	m.busy = true
	m.thinking = "retrying…"
	m.setBusyOverwrite("retrying the saved turn…")
	go func() {
		send(owner.retryLastTurn())
	}()
}

func (m *tuiModel) sendTurnDone(err error) {
	if turnSender == nil {
		return
	}
	if err != nil {
		turnSender(turnErrMsg{err: err.Error()})
		return
	}
	turnSender(turnDoneMsg{})
}

// turnSender delivers turn completion into the Bubble Tea loop. RunTUI
// wires this to Program.Send. Tests can replace it to observe completion.
var turnSender func(tea.Msg)

// setBusyOverwrite keeps a visible liveness line in the transcript while a
// turn is in flight. It replaces in place, so streamed output does not push
// duplicate "working…" lines down the screen.
func (m *tuiModel) setBusyOverwrite(text string) {
	m.applyOverwrite(core.Event{
		Kind: core.EvOverwrite,
		Key:  "tui-busy",
		Text: text,
	})
}

func (m *tuiModel) clearBusyOverwrite() {
	m.applyOverwrite(core.Event{
		Kind: core.EvOverwrite,
		Key:  "tui-busy",
		Meta: map[string]string{"clear": "1"},
	})
}

func (m *tuiModel) startBrowserPrompt(text string) {
	m.startPromptFrom(text, agent.InputFromBrowser)
}

// composerValue returns the exact pasted payload when the composer still
// contains that paste unmodified. Otherwise it returns the textarea value.
func (m *tuiModel) composerValue() string {
	if m.pasted && m.pasteRaw != "" && m.input.Value() == m.pasteSnapshot {
		return m.pasteRaw
	}
	return m.input.Value()
}

func (m *tuiModel) resetPasteState() {
	m.pasted = false
	m.pasteRaw = ""
	m.pasteSnapshot = ""
}

// applySize computes the viewport and input dimensions for the current
// terminal size. It centralizes the layout so transcript, composer, rail, and
// status fit without overlap.
func (m *tuiModel) applySize() {
	w, h := m.width, m.height
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	// The textarea accounts for its own prompt. At extreme widths, drop the
	// prompt so the composer cannot force a minimum width greater than the
	// terminal.
	prompt := "❯ "
	if w < lipgloss.Width(prompt)+1 {
		prompt = ""
	}
	m.input.Prompt = prompt
	m.input.SetWidth(w)
	inputRows := m.inputHeight()
	// Reserve at least one row for input, but never let the composer consume
	// the whole frame on a short terminal. The textarea scrolls internally
	// when its content exceeds this height.
	inputRows = min(inputRows, max(1, h-1))
	m.input.SetHeight(inputRows)
	topRows, statusRows := m.chromeRows(inputRows)
	railW := 0
	if w >= 80 {
		railW = 30
	}
	mainW := w
	if railW > 0 {
		// border left + padding left, matching renderRail.
		mainW -= railW + 2
		if mainW < 1 {
			mainW = 1
		}
	}
	vpHeight := h - topRows - statusRows - inputRows
	if vpHeight < 0 {
		vpHeight = 0
	}
	// Typing within the same wrapped composer row changes only the textarea.
	// Do not re-render the transcript unless its width or height changes.
	layoutChanged := m.vp.Width != mainW || m.vp.Height != vpHeight
	m.vp.Width = mainW
	m.vp.Height = vpHeight
	if layoutChanged {
		m.reflow()
	}
}

// inputHeight counts logical lines after wrapping in the textarea. The
// textarea owns the final render, including its own prompt and wrapping.
func (m *tuiModel) inputHeight() int {
	rows := m.input.LineCount()
	if m.input.Width() > 0 {
		rows = 0
		for _, line := range strings.Split(m.input.Value(), "\n") {
			rows += max(1, (lipgloss.Width(line)+m.input.Width()-1)/m.input.Width())
		}
	}
	if m.mlOn {
		rows = len(m.mlBuf) + 1
	}
	return min(max(rows, 1), m.input.MaxHeight)
}

// chromeRows reports the fixed rows above and below the transcript. The input
// is always shown; the top bar and status yield first on very short terminals
// so the frame never exceeds the available height.
func (m *tuiModel) chromeRows(inputRows int) (top, status int) {
	top, status = 1, 1
	switch {
	case m.height <= 1+inputRows:
		top, status = 0, 0
	case m.height <= 2+inputRows:
		top, status = 1, 0
	}
	return top, status
}

// reflow rebuilds the viewport content and pins to bottom. Rendered blocks are
// cached by line index and a content/width signature, so streaming updates only
// re-render the assistant block that changed instead of the whole transcript.
func (m *tuiModel) reflow() {
	w := m.vp.Width
	if w < 1 {
		w = 1
	}
	var b strings.Builder
	for i, l := range m.lines {
		var block string
		if body, ok := strings.CutPrefix(l, "\x00asst"); ok {
			sig := l + "\x00w=" + fmt.Sprint(w) + "\x00c=" + fmt.Sprint(core.UseColor)
			if m.blockSig[i] == sig {
				block = m.blockCache[i]
			} else {
				// Tables are already constrained to width by
				// renderMarkdownBlock; other assistant text needs soft
				// word-wrapping (the viewport clips rather than wraps).
				block = md.RenderMarkdownBlock(body, core.UseColor, w)
				m.blockSig[i] = sig
				m.blockCache[i] = block
			}
		} else if body, ok := strings.CutPrefix(l, "\x00raw"); ok {
			// Pre-formatted (diff) — verbatim, no wrap, no markdown.
			b.WriteString(body)
			b.WriteByte('\n')
			continue
		} else if body, ok := cutOverwritePrefix(l); ok {
			block = body
		} else {
			block = l
		}
		for _, line := range strings.Split(block, "\n") {
			b.WriteString(wrapLine(line, w))
			b.WriteByte('\n')
		}
	}
	// Drop cache entries for lines that no longer exist.
	for i := range m.blockCache {
		if i >= len(m.lines) {
			delete(m.blockCache, i)
			delete(m.blockSig, i)
		}
	}
	// Auto-scroll to follow new output ONLY if the user was already at the
	// bottom. If they scrolled up to read, don't yank them back — that's the
	// "text jumping" during streaming.
	wasAtBottom := m.vp.AtBottom()
	m.vp.SetContent(strings.TrimRight(b.String(), "\n"))
	if wasAtBottom {
		m.vp.GotoBottom()
	}
}

// wrapLine soft-wraps a single line to width w, EXCEPT table/box-drawing
// lines (which are already width-constrained and would be corrupted by
// re-wrapping). ANSI escape codes are preserved and don't count toward width.
func wrapLine(line string, w int) string {
	// Leave box-drawing (table) lines untouched — they're pre-fit.
	if strings.ContainsAny(line, "│┌┐└┘├┤┬┴┼─") {
		return line
	}
	return md.WrapANSI(line, w) // shared wrapper (indent-preserving, ANSI-aware)
}

func (m *tuiModel) View() string {
	if m.width == 0 {
		return "starting…"
	}
	railW := 30
	if m.width < 80 || m.vp.Height == 0 {
		railW = 0
	}

	// top bar
	th := m.thinking
	if th == "" && m.busy {
		th = "working…"
	}
	barText := ansi.Truncate(" agent · tui   "+th, m.width, "…")
	topRows, statusRows := m.chromeRows(m.input.Height())
	bar := stBar.Width(m.width).Render(barText)

	// main + rail
	main := m.vp.View()
	var body string
	if railW > 0 {
		body = lipgloss.JoinHorizontal(lipgloss.Top, main, m.renderRail(railW))
	} else {
		body = main
	}

	// status shows the local retry affordance while the model or tool work is
	// running. The bottom status line is the only persistent hint surface.
	in := m.input.View()
	status := stDim.Render(" enter to send · ctrl+c to quit")
	if m.owner != nil && m.owner.canRetry() {
		status = stDim.Render(" enter retries the saved turn · ctrl+c to quit")
	}
	if m.width < lipgloss.Width(status) {
		status = ansi.Truncate(status, m.width, "…")
	}

	rows := make([]string, 0, 4)
	if topRows > 0 {
		rows = append(rows, bar)
	}
	if m.vp.Height > 0 {
		rows = append(rows, body)
	}
	inRows := m.input.Height()
	if inRows < 1 {
		inRows = 1
	}
	in = lipgloss.NewStyle().Height(inRows).MaxHeight(inRows).Render(in)
	if statusRows > 0 {
		rows = append(rows, in, status)
	} else {
		rows = append(rows, in)
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

func (m *tuiModel) renderRail(w int) string {
	var b strings.Builder
	b.WriteString(stRailHd.Render("TODOS") + "\n")
	todos := m.todos
	if todos == nil {
		todos = []agent.TodoItem{}
	}
	if len(todos) == 0 {
		b.WriteString(stDim.Render("none") + "\n")
	} else {
		for _, t := range m.todos {
			box := "[ ]"
			if t.Done {
				box = "[x]"
			}
			line := box + " " + t.Text
			line = ansi.Truncate(line, max(1, w-1), "…")
			b.WriteString(stRail.Render(line) + "\n")
		}
	}
	return lipgloss.NewStyle().Width(w).Height(m.vp.Height).
		Border(lipgloss.NormalBorder(), false, false, false, true).
		BorderForeground(lipgloss.Color("8")).PaddingLeft(1).Render(b.String())
}

// RunTUI is the -tui entry point: it replaces the REPL loop. The owner is the
// only writer of canonical messages; Bubble Tea owns terminal input and the
// approval UI.
func RunTUI(baseURL, model string, sb *agent.Sandbox, st *agent.SessionStore, messages []core.Message) {
	if !agent.UseTTY() {
		fmt.Println("tui: no interactive terminal detected (stdin is not a TTY).")
		fmt.Println("     bubbletea needs a real terminal; that's why the TUI flashed and exited.")
		fmt.Println("     Options:")
		fmt.Println("       • run WITHOUT -tui for the plain REPL (works over pipes)")
		fmt.Println("       • use -headless and drive entirely from the web dashboard")
		return
	}
	_, stopRuntime := agent.EnsureRuntime()
	defer stopRuntime()
	agent.SilenceStdout(true) // the TUI owns the screen
	defer agent.SilenceStdout(false)
	// Direct engine writes must not compete with Bubble Tea's renderer.
	// Structured bus events still drive the TUI transcript.
	restoreSink := agent.SetOutputSink(agent.NewWriterOutputSink(io.Discard, false))
	defer restoreSink()
	defer agent.SetApprovalTerminal()
	core.SetBrowserIntake(true)
	defer core.SetBrowserIntake(false)

	owner := newTUIOwner(baseURL, model, sb, st, messages)
	var prog *tea.Program

	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(e core.Event) {
		if prog != nil {
			prog.Send(busMsg(e))
		}
	}))
	defer unsub()

	sendDone := func(err string) {
		if prog != nil {
			prog.Send(operationDoneMsg{err: err})
		}
	}
	submit := func(text string) {
		defer func() {
			if r := recover(); r != nil {
				sendDone(fmt.Sprintf("panic in turn: %v", r))
			}
		}()
		if err := owner.runPrompt(text); err != nil {
			sendDone(err.Error())
			return
		}
		sendDone("")
	}

	m := newTUIModel(submit, messages, st)
	m.owner = owner
	turnSender = func(msg tea.Msg) {
		if prog != nil {
			prog.Send(msg)
		}
	}
	// Commands ask questions through the same event loop as approvals.
	// The controller owns dispatch; the TUI only supplies the Interactor.
	owner.ctrl.SetInteractor(&tuiInteractor{send: func(req interactionRequestMsg) {
		turnSender(req)
	}})
	m.onShell = func(cmd string) {
		defer func() {
			if r := recover(); r != nil {
				sendDone(fmt.Sprintf("panic in shell: %v", r))
			}
		}()
		owner.runShell(cmd)
		sendDone("")
	}
	m.onFile = func(path string) {
		defer func() {
			if r := recover(); r != nil {
				sendDone(fmt.Sprintf("panic in file attach: %v", r))
			}
		}()
		owner.attachFile(path)
		sendDone("")
	}
	m.onCommand = func(cmd string) {
		defer func() {
			if r := recover(); r != nil {
				sendDone(fmt.Sprintf("panic in command: %v", r))
			}
		}()
		owner.runCommand(cmd)
		sendDone("")
	}

	prog = tea.NewProgram(m, tea.WithAltScreen())
	agent.SetApprovalTUI(func(id, prompt, tool string, allowAlways bool) agent.ApprovalDecision {
		resp := make(chan agent.ApprovalDecision, 1)
		prog.Send(approvalRequestMsg{id: id, prompt: prompt, tool: tool, allowAlways: allowAlways, resp: resp})
		select {
		case d := <-resp:
			return d
		case <-agent.RuntimeDone():
			return agent.ApproveDeny
		}
	})

	// Forward browser (dashboard) submissions into the tea loop. The TUI is
	// the only consumer while it owns the terminal; intake stops before the
	// queue watcher exits.
	stopWatch := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopWatch:
				return
			case text := <-core.BrowserSubmissions:
				prog.Send(browserPromptMsg{text: text})
			}
		}
	}()
	if _, err := prog.Run(); err != nil {
		core.EmitError("tui: " + err.Error())
	}
	agent.CancelRuntime()
	close(stopWatch)
	owner.shutdown()
}
