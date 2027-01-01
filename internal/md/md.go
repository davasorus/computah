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
	"html"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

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
	// width optionally overrides terminal-width wrapping for alternate
	// surfaces (the TUI viewport). Zero uses core.TermWidth().
	width int
	// wrap applies to no-color BlockRenderer output too. Terminal pipes keep
	// byte-exact markdown, so Writer leaves it false.
	wrap bool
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

func (m *Writer) lineWidth() int {
	if m.width > 0 {
		return m.width
	}
	return core.TermWidth()
}

func (m *Writer) emitAssistant(line string) {
	if m.emit != nil {
		m.emit(line)
		return
	}
	core.EmitAssistant(line)
}

// BlockRenderer incrementally renders a complete markdown answer for a
// fixed-width surface. It retains fence and table state, so a 2,000-line
// answer costs O(n) rather than re-rendering the whole answer per line.
type BlockRenderer struct {
	w   *Writer
	out *blockLineBuffer
	// source is the exact source consumed so far. AppendText resets when the
	// caller replaces or truncates it.
	source string
	// sourceLen is the number of bytes already consumed from source.
	sourceLen int
	partial   string
}

type blockLineBuffer struct {
	b strings.Builder
}

func (b *blockLineBuffer) Write(p []byte) (int, error) { return b.b.Write(p) }

func (b *blockLineBuffer) String() string {
	return strings.TrimSuffix(b.b.String(), "\n")
}

// NewBlockRenderer returns an incremental renderer. color selects ANSI
// styling; width is the surface width in terminal cells.
func NewBlockRenderer(color bool, width int) *BlockRenderer {
	out := &blockLineBuffer{}
	w := &Writer{out: out, color: &color, emit: func(string) {}, width: width, wrap: true}
	return &BlockRenderer{w: w, out: out}
}

// AppendLine feeds one completed source line to the renderer.
func (r *BlockRenderer) AppendLine(line string) { r.w.handleLine(line) }

// AppendText consumes only the newly appended part of the complete source.
// The caller passes the full source on each update. The renderer retains the
// incomplete tail until a newline arrives. Replacing or truncating source
// resets the renderer.
func (r *BlockRenderer) AppendText(src string) {
	if !strings.HasPrefix(src, r.source) {
		r.Reset()
	}
	chunk := src[len(r.source):]
	r.source = src
	r.sourceLen = len(src)
	for {
		i := strings.IndexByte(chunk, '\n')
		if i < 0 {
			r.partial += chunk
			return
		}
		r.w.handleLine(r.partial + chunk[:i])
		r.partial = ""
		chunk = chunk[i+1:]
	}
}

// AppendFinalLine renders a final partial source line in one-shot callers.
func (r *BlockRenderer) AppendFinalLine(line string) {
	if line != "" {
		r.w.handleLine(line)
	}
}

// RenderParts returns committed output and the current partial-line output.
// Committed output only grows by appending. The partial output is rendered
// against a copy of the state so tables and fences keep their context.
func (r *BlockRenderer) RenderParts(src string) (string, string) {
	r.AppendText(src)
	stable := r.out.String()
	if r.partial == "" {
		return stable, ""
	}
	w := *r.w
	tmp := &blockLineBuffer{}
	w.out = tmp
	w.pending = r.w.pending
	w.tableBuf = append([]string(nil), r.w.tableBuf...)
	w.handleLine(r.partial)
	return stable, tmp.String()
}

// Render returns committed output plus the current partial line.
func (r *BlockRenderer) Render(src string) string {
	stable, tail := r.RenderParts(src)
	if stable == "" {
		return tail
	}
	if tail == "" {
		return stable
	}
	return stable + "\n" + tail
}

// String returns the committed rendered output.
func (r *BlockRenderer) String() string { return r.out.String() }

// Flush resolves held table state and renders the final partial line.
func (r *BlockRenderer) Flush() {
	if r.partial != "" {
		r.w.handleLine(r.partial)
		r.partial = ""
	}
	r.w.Flush()
}

// Reset clears all incremental state.
func (r *BlockRenderer) Reset() {
	r.out = &blockLineBuffer{}
	r.w.out = r.out
	r.w.buf = nil
	r.w.scan = 0
	r.w.inFence = false
	r.w.pending = ""
	r.w.tableBuf = nil
	r.w.inTable = false
	r.sourceLen = 0
	r.source = ""
	r.partial = ""
}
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
		// Preserve fenced code (HTML examples belong there) and the fence
		// delimiter itself. Outside fences, model HTML/XML is markup, not
		// terminal text, so show its readable text content instead.
		rendered := line
		skip := false
		if !m.inFence && !strings.HasPrefix(strings.TrimSpace(line), "```") {
			hadContent := strings.TrimSpace(line) != ""
			rendered = stripHTMLForTerminalLine(line)
			skip = hadContent && rendered == ""
		}
		if !skip {
			_, _ = fmt.Fprintln(m.output(), WrapANSI(m.renderLine(rendered), m.lineWidth()))
		}
	} else {
		line := m.renderLine(line)
		if m.wrap {
			line = WrapANSI(line, m.lineWidth())
		}
		_, _ = fmt.Fprintln(m.output(), line) // byte-exact markdown for pipes/NO_COLOR
	}
	// The dashboard has a DOM-safe markdown renderer and needs the original
	// line. The terminal is a text surface: it must not show raw HTML/XML
	// markup from a model answer.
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
		rendered = renderTableANSI(t, RenderInline, StripMarkdown, m.lineWidth())
	} else {
		rendered = renderTablePlain(t, StripMarkdown, m.lineWidth())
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

// htmlTag matches markup-shaped runs. It is deliberately conservative: the
// first character must be a letter, '/', '!', or '?'. Comparisons such as
// "x < y > z" stay literal. Code spans and fences are protected by the
// caller, so examples such as `<details>` remain visible there.
var htmlTag = regexp.MustCompile(`</?[A-Za-z][^>]*>|<!--[\s\S]*?-->|<![^>]*>|<\?[\s\S]*?\?>`)

// htmlBlockTags separate structural HTML/XML elements in a terminal. Inline
// elements such as <code>, <strong>, and <span> are removed without adding a
// space so their text stays attached to the surrounding sentence.
var htmlBlockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true,
	"body": true, "br": true, "caption": true, "dd": true, "details": true,
	"dialog": true, "div": true, "dl": true, "dt": true, "fieldset": true,
	"figcaption": true, "figure": true, "footer": true, "form": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"head": true, "header": true, "hr": true, "html": true, "li": true,
	"main": true, "nav": true, "ol": true, "p": true, "pre": true,
	"section": true, "summary": true, "table": true, "tbody": true,
	"td": true, "tfoot": true, "th": true, "thead": true, "title": true,
	"tr": true, "ul": true,
}

// inlineHTMLTags are removed without adding a space so their text stays
// attached to the surrounding sentence. Only known HTML tag names are
// stripped: model text such as "List<string>", "if a < b > c", or
// "--out <dir>" is code, not markup.
var inlineHTMLTags = map[string]bool{
	"a": true, "abbr": true, "b": true, "bdi": true, "bdo": true,
	"cite": true, "code": true, "data": true, "dfn": true, "em": true,
	"i": true, "kbd": true, "mark": true, "q": true, "rp": true,
	"rt": true, "ruby": true, "s": true, "samp": true, "small": true,
	"span": true, "strong": true, "sub": true, "sup": true, "time": true,
	"u": true, "var": true, "wbr": true,
}

// knownHTMLTag reports whether name is a real HTML element. It prevents the
// terminal renderer from eating angle-bracket placeholders and comparisons.
func knownHTMLTag(name string) bool {
	name = strings.ToLower(name)
	return htmlBlockTags[name] || inlineHTMLTags[name]
}

var htmlTagName = regexp.MustCompile(`^</?\s*([A-Za-z0-9]+)`)
var htmlDropElement = []*regexp.Regexp{
	regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`),
	regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`),
	regexp.MustCompile(`(?is)<template\b[^>]*>.*?</template\s*>`),
	regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</noscript\s*>`),
}

// stripHTMLForTerminalLine converts one line of model HTML/XML into readable
// terminal text. Inline markup is removed, block markup becomes a space, and
// entities are decoded. Backtick spans are left alone so a model can still
// show literal markup as inline code.
func stripHTMLForTerminalLine(s string) string {
	parts := strings.Split(s, "`")
	for i, part := range parts {
		if i%2 == 1 {
			continue // inline code
		}
		for _, re := range htmlDropElement {
			part = re.ReplaceAllString(part, "")
		}
		part = htmlTag.ReplaceAllStringFunc(part, func(tag string) string {
			match := htmlTagName.FindStringSubmatch(tag)
			if len(match) != 2 {
				return tag
			}
			if htmlBlockTags[strings.ToLower(match[1])] {
				return " "
			}
			if knownHTMLTag(match[1]) {
				return ""
			}
			// Unknown names are placeholders or comparisons, not markup.
			return tag
		})
		parts[i] = html.UnescapeString(part)
	}
	s = strings.Join(parts, "`")
	// Preserve indentation that belongs to the source line. Tags at the
	// edges collapse to spaces, which we trim without losing indentation.
	indent := s[:len(s)-len(strings.TrimLeft(s, " \t"))]
	body := strings.TrimSpace(s)
	if body == "" {
		return ""
	}
	return indent + body
}

// stripHTMLForTerminal prepares a complete assistant block. Fenced code
// blocks are copied verbatim. Tag-only structural lines are omitted, and
// blank runs are collapsed so details/summary wrappers do not leave a trail
// of empty rows in the transcript.
func stripHTMLForTerminal(src string) string {
	lines := strings.Split(src, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			out = append(out, line)
			inFence = !inFence
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		hadContent := strings.TrimSpace(line) != ""
		line = stripHTMLForTerminalLine(line)
		if hadContent && line == "" {
			continue // structural wrapper only
		}
		out = append(out, line)
	}
	// Keep at most one blank line between paragraphs.
	collapsed := make([]string, 0, len(out))
	blank := false
	for _, line := range out {
		if strings.TrimSpace(line) == "" {
			if len(collapsed) > 0 && !blank {
				collapsed = append(collapsed, "")
			}
			blank = true
			continue
		}
		collapsed = append(collapsed, line)
		blank = false
	}
	for len(collapsed) > 0 && collapsed[len(collapsed)-1] == "" {
		collapsed = collapsed[:len(collapsed)-1]
	}
	return strings.Join(collapsed, "\n")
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
	// The TUI renders assistant text as a block. Convert HTML/XML wrappers
	// before the markdown pass so <details> and similar model output does
	// not appear as literal tag soup. Fenced code and inline code are kept
	// verbatim. The dashboard still receives the original markdown.
	src = stripHTMLForTerminal(src)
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
	// Process strong markers first so a bold span does not leave single
	// asterisks for the emphasis pass. Delimiter runs follow the CommonMark
	// flanking rules, which keeps intraword asterisks (2*3*4) and
	// multiplication signs literal.
	return renderDelimited(s, "*")
}

type emphMarker struct {
	marker         string
	start, end     int
	canOpen        bool
	canClose       bool
	opener, closer int // indexes of the paired markers, -1 when unpaired
}

func renderDelimited(s, marker string) string {
	markers := scanEmphMarkers(s, marker)
	var stack []*emphMarker
	for i := range markers {
		m := &markers[i]
		if m.canClose {
			for j := len(stack) - 1; j >= 0; j-- {
				open := stack[j]
				if open.marker != m.marker {
					continue
				}
				open.closer = i
				m.opener = j
				stack = stack[:j]
				break
			}
		}
		if m.canOpen {
			stack = append(stack, m)
		}
	}
	var b strings.Builder
	pos := 0
	for i := range markers {
		m := &markers[i]
		b.WriteString(s[pos:m.start])
		if m.closer >= 0 {
			b.WriteString(emphasisOn(m.marker))
		}
		if m.opener >= 0 {
			b.WriteString(emphasisOff(m.marker))
		}
		if m.closer < 0 && m.opener < 0 {
			b.WriteString(m.marker)
		}
		pos = m.end
	}
	b.WriteString(s[pos:])
	return b.String()
}

func emphasisOn(marker string) string {
	if marker == "**" {
		return "\033[1m"
	}
	return "\033[3m"
}

func emphasisOff(marker string) string {
	if marker == "**" {
		return "\033[22m"
	}
	return "\033[23m"
}

// scanEmphMarkers finds delimiter runs. It reports the CommonMark flanking
// properties for each run. Intraword single asterisks are neither openers
// nor closers, so arithmetic stays literal.
func scanEmphMarkers(s string, marker string) []emphMarker {
	var markers []emphMarker
	for i := 0; i < len(s); {
		if s[i] != marker[0] {
			i++
			continue
		}
		run := 0
		for i+run < len(s) && s[i+run] == marker[0] {
			run++
		}
		// Split a run into strong markers and at most one emphasis marker.
		pos := i
		left := run
		for left > 0 {
			m := "*"
			if left >= 2 {
				m = "**"
			}
			prev := neighborBefore(s, pos)
			next := neighborAfter(s, pos+len(m))
			leftFlank := !isSpace(next) && (!isPunct(next) || isSpace(prev) || isPunct(prev))
			rightFlank := !isSpace(prev) && (!isPunct(prev) || isSpace(next) || isPunct(next))
			canOpen := leftFlank
			canClose := rightFlank
			if m == "*" {
				canOpen = leftFlank && (!rightFlank || isPunct(prev))
				canClose = rightFlank && (!leftFlank || isPunct(next))
			}
			markers = append(markers, emphMarker{
				marker: m, start: pos, end: pos + len(m),
				canOpen: canOpen, canClose: canClose,
				opener: -1, closer: -1,
			})
			pos += len(m)
			left -= len(m)
		}
		i += run
	}
	return markers
}

func neighborBefore(s string, pos int) rune {
	if pos <= 0 {
		return '\n'
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	return r
}

func neighborAfter(s string, pos int) rune {
	if pos >= len(s) {
		return '\n'
	}
	r, _ := utf8.DecodeRuneInString(s[pos:])
	return r
}

func isSpace(r rune) bool {
	return r == '\n' || unicode.IsSpace(r)
}

func isPunct(r rune) bool {
	return r != '\n' && (unicode.IsPunct(r) || unicode.IsSymbol(r))
}
