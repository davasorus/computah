// stdout subscriber — renders bus events to the terminal.
//
// This is the first (and during migration, primary) event subscriber. It
// reproduces the exact terminal styling the direct fmt.Println sites use, so
// when a print site is migrated from fmt.Println("x") to emitLine("x") the
// visible output is unchanged. The TUI and dashboard are alternate
// subscribers that will render the same events differently.
//
// The color hint on an event maps to the same ANSI codes tint() uses. A
// subscriber may be silenced (the TUI installs itself and silences stdout,
// since it owns the screen).
//
// In-place lines (EvOverwrite, e.g. a spinner or progress counter) are a
// special case: at most one is "open" at a time. Opening one erases and
// replaces whatever was there before; any OTHER event first erases it, the
// same way term.go's spinner erases itself the moment real output starts, so
// a fast-moving status line never leaves stale text mixed into the
// transcript.
package agent

import (
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"

	"github.com/davasorus/computah/internal/core"
)

type stdoutSubscriber struct {
	silent bool // TUI sets this so stdout doesn't fight the full-screen UI

	mu       sync.Mutex
	owActive bool // an EvOverwrite line is currently open on the terminal
}

var stdoutSub = &stdoutSubscriber{}

// eraseOverwrite erases the currently-open in-place line, if any. Callers
// hold s.mu.
func (s *stdoutSubscriber) eraseOverwriteLocked() {
	if s.owActive {
		outputText("\r\033[K")
		s.owActive = false
	}
}

// println erases any open overwrite line, then prints a normal line.
func (s *stdoutSubscriber) println(line string) {
	s.printlnRendered(line, false)
}

func (s *stdoutSubscriber) printlnRendered(line string, raw bool) {
	s.printlnStyled(line, "", raw)
}

// printlnStyled sanitizes and wraps first, then applies color. Applying ANSI
// before wrapping makes the escape bytes look like content to the sanitizer.
func (s *stdoutSubscriber) printlnStyled(line, color string, raw bool) {
	s.mu.Lock()
	s.eraseOverwriteLocked()
	s.mu.Unlock()
	rendered := displayLine(line, layoutWidth(), raw)
	if color != "" {
		rendered = tint(color, rendered)
	}
	outputLine(rendered)
}

// toolCallLine keeps a tool call readable when its arguments need to wrap.
// The first row identifies the tool; continuation rows align under the
// argument text rather than leaving a lone glyph on a narrow terminal.
func toolCallLine(st core.EventStyle, tool, text, suffix string) string {
	name := strings.TrimSpace(st.Pad() + st.Glyph + " " + tool)
	args := text + suffix
	width := layoutWidth()
	if ansi.StringWidth(name+args) <= width {
		return name + args
	}
	// A pathological tool name can be wider than the viewport. Keep the
	// glyph attached to the first chunk instead of letting the wrapper treat
	// it as a separate word and orphaning it on its own row.
	if ansi.StringWidth(name)+1 > width {
		prefix := st.Pad() + st.Glyph + " "
		body := tool + text + suffix
		if ansi.StringWidth(prefix) >= width {
			return wrapBlock(st.Pad()+st.Glyph+" "+body, width)
		}
		firstWidth := max(1, width-ansi.StringWidth(prefix))
		first := ansi.Truncate(body, firstWidth, "")
		rest := strings.TrimPrefix(body, first)
		var b strings.Builder
		b.WriteString(prefix + first)
		if rest != "" {
			b.WriteString("\n")
			appendWrapped(&b, "  ", "  ", rest, width)
		}
		return b.String()
	}
	var b strings.Builder
	appendWrapped(&b, name, "  ", args, width)
	return b.String()
}

func (s *stdoutSubscriber) OnEvent(e Event) {
	if s.silent {
		return
	}
	switch e.Kind {
	case EvToken, EvAssistant:
		// Assistant content is printed directly to the terminal by the
		// mdWriter (with ANSI markdown rendering). These events exist ONLY
		// for alternate subscribers (dashboard/TUI); the stdout subscriber
		// must ignore them or the terminal double-prints.
		return
	case EvOverwrite:
		s.onOverwrite(e)
	case EvToolCall:
		suffix := ""
		if e.Meta["inline"] == "1" {
			suffix = " [inline]"
		}
		// Show the tool name, but no synthetic parentheses when there is
		// nothing to display. This keeps argument-free calls readable.
		text := ""
		if e.Text != "" {
			text = "(" + core.LogSafe(e.Text) + ")"
		}
		st := core.StyleFor(EvToolCall)
		s.printlnStyled(toolCallLine(st, core.LogSafe(e.Tool), text, suffix), cDim, false)
	case EvToolDone:
		if e.Text != "" {
			st := core.StyleFor(EvToolDone)
			s.printlnStyled(st.Pad()+st.Glyph+" "+e.Text, cDim, false)
		}
	case EvApproval:
		// Approvals are interactive transcript entries. Web mode renders
		// buttons; the terminal broker renders its own panel. Ignore the
		// bus copy here so one request never appears twice.
		return
	case EvError:
		color := e.Color
		if color == "" {
			color = core.ANSIForRole(core.RoleError)
		}
		s.printlnStyled(e.Text, color, false)
	case EvStatus:
		s.printlnStyled(e.Text, e.Color, false)
	case EvThinking:
		// Thinking progress is handled by the live spinner today; the bus
		// event exists for the TUI/dashboard. stdout stays quiet to avoid
		// double-rendering against the spinner.
	case EvStats:
		s.printlnStyled(e.Text, core.ANSIForRole(core.RoleDim), false)
	case EvLine:
		if e.Meta["raw"] == "1" {
			// Diff text carries computah's SGR styling plus file content.
			// Preserve styling but strip cursor/OSC/DCS sequences.
			s.printlnStyled(e.Text, "", true)
		} else {
			s.printlnStyled(e.Text, e.Color, false)
		}
	case EvUser:
		// The user already sees what they typed; no echo needed on stdout.
	}
}

// onOverwrite renders an in-place update or clear. Without a real terminal
// (useColor false — piped/redirected output) there's no cursor to erase, so
// it degrades to plain scrolling lines rather than silently dropping the
// status entirely.
func (s *stdoutSubscriber) onOverwrite(e Event) {
	safeText := core.LogSafe(e.Text)
	if !outputIsTerminal() {
		if e.Meta["clear"] != "1" && safeText != "" {
			outputLine(safeText)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eraseOverwriteLocked()
	if e.Meta["clear"] == "1" {
		return
	}
	line := truncateCells(safeText, max(1, layoutWidth()-1))
	if e.Color != "" {
		line = tint(e.Color, line)
	}
	outputText("\r\033[K" + line)
	s.owActive = true
}
