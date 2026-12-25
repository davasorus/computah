package agent

import (
	"bytes"
	"fmt"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/md"
)

// terminalWidth is a seam for deterministic viewport tests. Production reads
// the live terminal width, so resizing is honored on the next rendered line.
var terminalWidth = core.TermWidth

const defaultLayout = 80

// layoutWidth returns a usable column count. A minimum keeps arithmetic
// sane on a pathologically small terminal; normal terminals use their full
// current width.
func layoutWidth() int {
	w := terminalWidth()
	if w <= 0 {
		w = defaultLayout
	}
	if w < 8 {
		return 8
	}
	return w
}

// cleanBlock removes terminal control sequences while preserving intentional
// line breaks. Ordinary model/user text uses StripEscapes; pre-styled diffs
// use TermSafe, which keeps SGR color but removes cursor and clipboard codes.
func cleanBlock(s string, raw bool) string {
	if raw {
		s = core.TermSafe(s)
	} else {
		s = core.StripEscapes(s)
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\t", "    ")
}

// wrapBlock wraps each logical line independently. WrapANSI preserves ANSI
// styling and indentation; the truncation fallback also bounds pre-rendered
// tables, which the wrapper intentionally leaves alone.
func wrapBlock(s string, width int) string {
	if width < 1 {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		wrapped := md.WrapANSI(line, width)
		parts := strings.Split(wrapped, "\n")
		for j, part := range parts {
			if ansi.StringWidth(part) > width {
				parts[j] = ansi.Truncate(part, width, "")
			}
		}
		lines[i] = strings.Join(parts, "\n")
	}
	return strings.Join(lines, "\n")
}

// displayLine is the common path for transcript events. Sanitization and
// wrapping happen before the caller applies color, so escape sequences never
// distort width calculations.
func displayLine(s string, width int, raw bool) string {
	return wrapBlock(cleanBlock(s, raw), width)
}

// appendWrapped writes text with a prefix and a continuation prefix. Both
// prefixes count toward the viewport width. The returned block has no
// trailing newline.
func appendWrapped(b *strings.Builder, firstPrefix, continuationPrefix, text string, width int) {
	contentWidth := max(1, width-max(ansi.StringWidth(firstPrefix), ansi.StringWidth(continuationPrefix)))
	parts := strings.Split(wrapBlock(text, contentWidth), "\n")
	for i, part := range parts {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if i == 0 {
			b.WriteString(firstPrefix)
		} else {
			b.WriteString(continuationPrefix)
		}
		b.WriteString(part)
	}
}

// appendHardWrapped never truncates and has no box-drawing exemption. Security
// decisions must show every byte of the value.
func appendHardWrapped(b *strings.Builder, first, cont, text string, width int) {
	w := max(1, width-max(ansi.StringWidth(first), ansi.StringWidth(cont)))
	for i, part := range strings.Split(ansi.Hardwrap(text, w, true), "\n") {
		if i == 0 {
			b.WriteString(first + part)
		} else {
			b.WriteString("\n" + cont + part)
		}
	}
}

// shortPrompt keeps an interactive question on one terminal row. Long
// details belong in the transcript above, not in the input line.
func shortPrompt(s string) string {
	s = strings.TrimSpace(cleanBlock(s, false))
	w := layoutWidth()
	if ansi.StringWidth(s) > w-1 {
		s = ansi.Truncate(s, max(1, w-1), "…")
	}
	return s + " "
}

func commandStatusLine(prefix, command, suffix string) string {
	command = strings.Join(strings.Fields(cleanBlock(command, false)), " ")
	suffix = strings.Join(strings.Fields(cleanBlock(suffix, false)), " ")
	width := max(1, layoutWidth()-1)
	prefix = ansi.Truncate(prefix, width, "…")
	remaining := max(0, width-ansi.StringWidth(prefix))
	// Reserve room for the command before the reason. On a narrow row, a
	// verbose reason must not reduce the command to its first word.
	const minCommandWidth = 12
	if ansi.StringWidth(suffix) > max(0, remaining-minCommandWidth) {
		suffix = ansi.Truncate(suffix, max(0, remaining-minCommandWidth), "…")
	}
	commandWidth := max(1, remaining-ansi.StringWidth(suffix))
	command = ansi.Truncate(command, commandWidth, "…")
	return ansi.Truncate(prefix+command+suffix, width, "…")
}

// approvalPanel renders a visually distinct approval request. Every line is
// bounded to the viewport. The short action line and the input prompt make
// the required decision unambiguous.
func approvalPanel(title string, rows [][2]string, actions string) string {
	width := layoutWidth()
	title = cleanBlock(title, false)
	if title == "" {
		title = "Approval required"
	}

	var body strings.Builder
	appendWrapped(&body, "  ╭─ ", "  │   ", title, width)
	for _, row := range rows {
		label, value := row[0], row[1]
		if strings.TrimSpace(value) == "" {
			continue
		}
		label = cleanBlock(label, false)
		value = cleanBlock(value, false)
		value = strings.ReplaceAll(value, "\n", " ↵ ")
		prefix := "  │ " + label
		if label != "" {
			prefix += ": "
		}
		// Approval rows are the security decision itself: do not hide the tail
		// of a command or path behind an ellipsis. Wrap the complete value
		// under the label and keep one column free for the terminal.
		continuation := "  │ " + strings.Repeat(" ", max(0, ansi.StringWidth(prefix)-4))
		body.WriteString("\n")
		var row strings.Builder
		appendHardWrapped(&row, prefix, continuation, value, max(1, width-1))
		body.WriteString(row.String())
	}
	body.WriteString("\n  │")
	appendWrapped(&body, "  │ ", "  │ ", actions, width)
	appendWrapped(&body, "  ╰─ ", "     ", "Choose an action", width)
	return body.String()
}

// approvalActions uses one line when all choices fit. Narrow terminals get
// one choice per row instead of a truncated action list.
func approvalActions(always string) string {
	actions := [][2]string{{"y", "run once"}}
	if always != "" {
		actions = append(actions, [2]string{"a", "always allow exact"})
	}
	actions = append(actions, [2]string{"n", "deny (default)"})

	sep := "   "
	oneLine := ""
	for i, action := range actions {
		if i > 0 {
			oneLine += sep
		}
		oneLine += "[" + action[0] + "] " + action[1]
	}
	// The panel contributes "  │ " on the first row and "  │ " on
	// continuation rows.
	if ansi.StringWidth(oneLine)+4 <= layoutWidth() {
		return oneLine
	}
	lines := make([]string, 0, len(actions))
	for _, action := range actions {
		lines = append(lines, "["+action[0]+"] "+action[1])
	}
	return strings.Join(lines, "\n")
}

func formatCommandApproval(title, command, dir, always string) string {
	return approvalPanel(title, [][2]string{
		{"command", command},
		{"directory", dir},
	}, approvalActions(always))
}

func formatSimpleApproval(title, detail, always string) string {
	var rows [][2]string
	if detail != "" {
		rows = append(rows, [2]string{"details", detail})
	}
	return approvalPanel(title, rows, approvalActions(always))
}

// viewportWriter turns arbitrary command output into readable, bounded
// transcript lines. It buffers partial lines, preserves newlines, and adds a
// consistent gutter so command output cannot be confused with prose.
type viewportWriter struct {
	mu     sync.Mutex
	buf    []byte
	width  func() int
	prefix string

	// Terminal output is a preview. The command result still retains the
	// complete bounded tail for the model and for callers.
	maxLines int
	lines    int
	dropped  int
}

func newViewportWriter(width func() int, prefix string) *viewportWriter {
	if width == nil {
		width = layoutWidth
	}
	return &viewportWriter{width: width, prefix: prefix, maxLines: 12}
}

func (w *viewportWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := string(w.buf[:i])
		w.buf = append(w.buf[:0], w.buf[i+1:]...)
		w.writeLineLocked(line)
	}
	return len(p), nil
}

func (w *viewportWriter) writeLineLocked(line string) {
	// Keep the last terminal column unused. A row filled to exactly the
	// terminal width can trigger an extra auto-wrap on some terminals.
	width := max(1, w.width()-ansi.StringWidth(w.prefix)-1)
	for _, part := range strings.Split(wrapBlock(cleanBlock(line, true), width), "\n") {
		if w.maxLines > 0 && w.lines >= w.maxLines {
			w.dropped++
			continue
		}
		outputText(w.prefix + part + "\n")
		w.lines++
	}
}

// Flush emits a final partial line and, when the preview limit was reached,
// a compact truncation notice. It must be called after the command exits so
// output without a trailing newline is not lost.
func (w *viewportWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		line := string(w.buf)
		w.buf = nil
		w.writeLineLocked(line)
	}
	if w.dropped > 0 {
		outputText(w.prefix + fmt.Sprintf("… %d more output rows not shown", w.dropped) + "\n")
	}
}
