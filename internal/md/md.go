// Streaming markdown → ANSI renderer for model output.
//
// The model's replies are markdown; printing them raw means literal **bold**
// and unhighlighted code fences all day. This renderer styles them for the
// terminal: bold/italic/inline-code spans, dim bullets, bold headers, and
// colored code-fence blocks.
//
// It's LINE-buffered by design: tokens accumulate until a newline, then the
// completed line renders with the correct fence state. Styling half a line
// correctly is impossible (a ` or ** may not have arrived yet), and at local
// generation speeds line-by-line output reads naturally. Flush() emits any
// final partial line (rendered best-effort) at end of turn.
//
// When stdout isn't a terminal (NO_COLOR, pipes), tokens pass through
// untouched — byte-exact markdown for scripts.
package md

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

type Writer struct {
	buf      []byte // unconsumed bytes of the current line
	scan     int    // start of the unsearched suffix in buf
	inFence  bool
	pending  string   // a held-back line awaiting lookahead (table detection)
	tableBuf []string // accumulating table lines when inTable
	inTable  bool

	out   io.Writer
	color *bool
	emit  func(string)
}

func NewMDWriter() *Writer { return &Writer{} }

// NewMDWriterWithOptions redirects terminal output and assistant events.
// A nil emit uses core.EmitAssistant. The caller owns out.
func NewMDWriterWithOptions(out io.Writer, color bool, emit func(string)) *Writer {
	return &Writer{out: out, color: &color, emit: emit}
}

func (m *Writer) output() io.Writer {
	if m.out != nil {
		return m.out
	}
	return os.Stdout
}

func (m *Writer) useColor() bool {
	if m.color != nil {
		return *m.color
	}
	return core.UseColor
}

func (m *Writer) emitAssistant(line string) {
	if m.emit != nil {
		m.emit(line)
		return
	}
	core.EmitAssistant(line)
}

// Write consumes a streamed token, printing every completed line.
func (m *Writer) Write(tok string) {
	m.buf = append(m.buf, tok...)
	// Scan only bytes that arrived since the last call. lineStart tracks
	// consumed input independently from the search offset: when no newline
	// arrives, the whole buffer remains unconsumed.
	lineStart, search := 0, m.scan
	for {
		i := bytes.IndexByte(m.buf[search:], '\n')
		if i < 0 {
			break
		}
		i += search
		m.handleLine(string(m.buf[lineStart:i]))
		lineStart = i + 1
		search = lineStart
	}
	if lineStart > 0 {
		m.buf = append(m.buf[:0], m.buf[lineStart:]...)
	}
	m.scan = len(m.buf)
}

// handleLine processes one completed line with one-line lookahead so tables
// (which need header+separator+rows together) can be detected and buffered
// while everything else streams immediately. The `pending` field holds a
// candidate table-header line until the next line reveals whether it's a
// table (separator follows) or ordinary text.
func (m *Writer) handleLine(line string) {
	// Inside a fence, tables don't apply — stream directly.
	if m.inFence || strings.HasPrefix(strings.TrimSpace(line), "```") {
		m.flushPending()
		m.emitLine(line)
		return
	}
	if m.inTable {
		if strings.TrimSpace(line) != "" && looksLikeTableRow(line) {
			m.tableBuf = append(m.tableBuf, line)
			return
		}
		// table ended — render it, then process this line normally
		m.flushTable()
		m.handleLine(line)
		return
	}
	if m.pending != "" {
		// We held a candidate header; is THIS line a separator?
		if isTableSeparator(line) {
			m.inTable = true
			m.tableBuf = []string{m.pending, line}
			m.pending = ""
			return
		}
		// not a table — emit the held line, fall through for this one
		prev := m.pending
		m.pending = ""
		m.emitLine(prev)
	}
	// Could this line START a table? Hold it to peek at the next line.
	if looksLikeTableRow(line) && strings.TrimSpace(line) != "" {
		m.pending = line
		return
	}
	m.emitLine(line)
}

// emitLine renders and outputs a single non-table line to stdout + the bus.
// The rendered line is word-wrapped to the terminal width so long prose and
// list items don't overflow (the terminal would otherwise hard-wrap mid-word
// or scroll horizontally). The bus gets the RAW line (the dashboard/TUI wrap
// themselves). No-color mode stays byte-exact for pipes.
//
// Model output is untrusted terminal input. Strip any escape sequences the
// model emitted before either rendering or storing it; otherwise a reply can
// move the cursor, clear the screen, or write the clipboard with OSC 52.
func (m *Writer) emitLine(line string) {
	line = core.StripEscapes(line)
	if m.useColor() {
		_, _ = fmt.Fprintln(m.output(), WrapANSI(m.renderLine(line), core.TermWidth()))
	} else {
		_, _ = fmt.Fprintln(m.output(), line) // byte-exact markdown for pipes/NO_COLOR
	}
	m.emitAssistant(line)
}

// flushPending emits any held candidate line as ordinary text.
func (m *Writer) flushPending() {
	if m.pending != "" {
		m.emitLine(m.pending)
		m.pending = ""
	}
}

// flushTable parses the buffered table lines and emits a rendered table.
func (m *Writer) flushTable() {
	if len(m.tableBuf) < 2 {
		for _, l := range m.tableBuf {
			m.emitLine(l)
		}
		m.tableBuf, m.inTable = nil, false
		return
	}
	t, _ := parseTable(m.tableBuf, 0)
	var rendered string
	if m.useColor() {
		rendered = renderTableANSI(t, RenderInline, StripMarkdown, core.TermWidth())
	} else {
		rendered = renderTablePlain(t, StripMarkdown, core.TermWidth())
	}
	_, _ = fmt.Fprintln(m.output(), rendered)
	// The dashboard gets the RAW markdown lines (it renders its own HTML).
	for _, l := range m.tableBuf {
		m.emitAssistant(l)
	}
	m.tableBuf, m.inTable = nil, false
}

// Flush drains any held state at end of turn: an in-progress table, a
// pending candidate line, and any partial (newline-less) buffered text.
func (m *Writer) Flush() {
	// Complete any buffered whole line first (rare: stream ended mid-line).
	if s := m.buf; len(s) > 0 {
		// Treat a trailing partial line as a completed line for rendering.
		m.handleLine(string(s))
		m.buf = nil
	}
	m.scan = 0
	if m.inTable {
		m.flushTable()
	}
	m.flushPending()
	m.inFence = false
}

func (m *Writer) renderLine(line string) string {
	trimmed := strings.TrimSpace(line)
	// Fence delimiters toggle state and render as a dim rule with the
	// language tag, visually bracketing the block.
	if strings.HasPrefix(trimmed, "```") {
		lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
		m.inFence = !m.inFence
		rule := "──────────"
		if m.inFence && lang != "" {
			return core.Tint(core.ColorDim, "┌─ "+lang+" "+rule)
		}
		if m.inFence {
			return core.Tint(core.ColorDim, "┌─"+rule)
		}
		return core.Tint(core.ColorDim, "└─"+rule)
	}
	if m.inFence {
		// Code: no inline styling (backticks/asterisks are CODE here),
		// cyan body with a dim gutter.
		return core.Tint(core.ColorDim, "│ ") + core.Tint(core.ColorCyan, line)
	}
	// Headers: whole line bold, hashes dimmed away.
	if strings.HasPrefix(trimmed, "#") {
		text := strings.TrimLeft(trimmed, "#")
		return "\033[1m" + strings.TrimSpace(text) + "\033[0m"
	}
	// Bullets: - / * become a proper bullet glyph (indent preserved).
	if rest, ok := strings.CutPrefix(strings.TrimLeft(line, " "), "- "); ok {
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		return indent + core.Tint(core.ColorDim, "•") + " " + RenderInline(rest)
	}
	if rest, ok := strings.CutPrefix(strings.TrimLeft(line, " "), "* "); ok {
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		return indent + core.Tint(core.ColorDim, "•") + " " + RenderInline(rest)
	}
	return RenderInline(line)
}

// RenderInline styles `code`, **bold**, and *italic* spans. Inline code is
// handled first by splitting on backticks so its content is protected from
// bold/italic processing — asterisks inside `code` are code.
// RenderMarkdownBlock renders a COMPLETE markdown string (not streaming) to
// ANSI (color) or aligned plain text. Used where the full text is already in
// hand — the TUI viewport re-renders the whole assistant block each update,
// and this keeps its tables/headings/emphasis identical to the CLI's
// streaming renderer. Both go through the same mdtable + renderLine code.
func RenderMarkdownBlock(src string, color bool, maxWidth int) string {
	lines := strings.Split(src, "\n")
	var out []string
	w := &Writer{}
	i := 0
	for i < len(lines) {
		line := lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if color {
				out = append(out, w.renderLine(line))
			} else {
				out = append(out, line)
			}
			i++
			continue
		}
		if !w.inFence && looksLikeTableRow(line) && strings.TrimSpace(line) != "" &&
			i+1 < len(lines) && isTableSeparator(lines[i+1]) {
			tbl, next := parseTable(lines, i)
			if color {
				out = append(out, renderTableANSI(tbl, RenderInline, StripMarkdown, maxWidth))
			} else {
				out = append(out, renderTablePlain(tbl, StripMarkdown, maxWidth))
			}
			i = next
			continue
		}
		if color {
			out = append(out, w.renderLine(line))
		} else {
			out = append(out, line)
		}
		i++
	}
	return strings.Join(out, "\n")
}

// StripMarkdown removes inline markdown markers so display width can be
// measured accurately (a **bold** cell is 4 chars wider than it looks).
func StripMarkdown(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "~~", "")
	s = strings.ReplaceAll(s, "`", "")
	// single-asterisk emphasis
	s = strings.ReplaceAll(s, "*", "")
	return s
}

func RenderInline(s string) string {
	parts := strings.Split(s, "`")
	if len(parts)%2 == 0 {
		// Unbalanced backticks — don't guess, style only emphasis.
		return renderEmphasis(s)
	}
	var b strings.Builder
	for i, p := range parts {
		if i%2 == 1 {
			b.WriteString("\033[36m" + p + "\033[0m") // inline code: cyan
		} else {
			b.WriteString(renderEmphasis(p))
		}
	}
	return b.String()
}

func renderEmphasis(s string) string {
	s = replacePaired(s, "**", "\033[1m", "\033[22m") // bold
	s = replacePaired(s, "*", "\033[3m", "\033[23m")  // italic
	return s
}

// replacePaired swaps balanced marker pairs for on/off ANSI codes, leaving
// unbalanced markers untouched (a lone * is probably multiplication).
func replacePaired(s, marker, on, off string) string {
	if strings.Count(s, marker)%2 != 0 {
		return s
	}
	var b strings.Builder
	open := false
	for {
		i := strings.Index(s, marker)
		if i == -1 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		if open {
			b.WriteString(off)
		} else {
			b.WriteString(on)
		}
		open = !open
		s = s[i+len(marker):]
	}
}
