package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/muesli/cancelreader"
	"golang.org/x/term"

	"github.com/davasorus/computah/internal/core"
)

// ---------- Input ownership ----------
//
// TWO input paths, exactly one active per process:
//
//  1. TTY (interactive use): a shared x/term line editor owns stdin. It
//     provides real line editing — Up/Down history, Left/Right cursor
//     movement — and bracketed paste, so a multi-line paste arrives as ONE
//     message. Raw mode is entered only WHILE a prompt is active and
//     restored immediately after, so Ctrl+C during a model turn still
//     raises SIGINT and interrupts the request as before.
//
//  2. Non-TTY (pipes, tests): one goroutine scans stdin into the lines
//     channel, exactly as before.
//
// Everything that needs input — the REPL prompt, multi-line blocks,
// run_command/fetch confirmations — goes through askLine/readInput, which
// route to whichever path is active. Nothing else touches stdin.

var lines = make(chan string, 8)

// ttyReadMu serializes complete terminal operations (a line, a multi-line
// block, or a confirmation). A browser wake interrupts only an idle prompt;
// it must never consume a confirmation answer.
var ttyReadMu sync.Mutex

// activeTTYRead cancels the in-flight terminal read. Cancellation happens
// before the caller emits output so raw mode cannot leak into the turn.
var activeTTYRead struct {
	sync.Mutex
	cancel  func()
	pending bool
}

func setActiveTTYReadCancel(fn func()) {
	activeTTYRead.Lock()
	activeTTYRead.cancel = fn
	pending := activeTTYRead.pending
	activeTTYRead.pending = false
	activeTTYRead.Unlock()
	// A browser submission can arrive between the queue drain and the
	// terminal read. Honor it instead of losing the wake-up.
	if pending {
		fn()
	}
}

func clearActiveTTYReadCancel() {
	activeTTYRead.Lock()
	activeTTYRead.cancel = nil
	activeTTYRead.pending = false
	activeTTYRead.Unlock()
}

func cancelActiveTTYRead() {
	activeTTYRead.Lock()
	fn := activeTTYRead.cancel
	if fn == nil {
		activeTTYRead.pending = true
	}
	activeTTYRead.Unlock()
	if fn != nil {
		fn()
	}
}

// InputSubmission is one complete frontend submission. Source lets the
// controller distinguish typed commands from literal pasted/browser text.
type InputSubmission struct {
	Text   string
	Source InputSource
}

// ttyIn/ttyOut are swappable so pty tests can drive the REAL terminal code
// path; forceTTY lets those tests opt in even though the test process's
// stdin isn't a terminal.
var (
	// term.IsTerminal is a real isatty check — a plain char-device test is
	// fooled by /dev/null (which is exactly what `go test` wires to stdin).
	stdinTTY = term.IsTerminal(int(os.Stdin.Fd()))
	forceTTY bool
	ttyIn    *os.File  = os.Stdin
	ttyOut   io.Writer = os.Stdout

	uiMu   sync.Mutex
	uiTerm *term.Terminal // shared instance: its buffer and HISTORY must persist across reads

	// completionOutput receives ambiguous Tab candidates. Nil means the
	// shared terminal's Write path, which clears and repaints the prompt.
	completionOutput io.Writer
)

func useTTY() bool { return forceTTY || stdinTTY }

// termWidth returns the terminal's column count, or a conservative default
// when it can't be determined. Tries several fds (stdout/stderr/stdin) and
// the COLUMNS env var, because under WSL/PowerShell GetSize on stdout can
// fail even when the session is a real terminal. A too-large value causes
// tables and wrapped text to overflow and cascade, so the fallback is
// deliberately conservative.

// initInput starts whichever input path this process needs.
func initInput() {
	if useTTY() {
		return // the line editor reads on demand; no background goroutine
	}
	startStdinReader()
}

var stdinReaderOnce sync.Once

// startStdinReader starts the process-wide stdin fan-in once. Tests and
// embedders may call Run more than once in one process; restarting this reader
// would race the previous goroutine and close an already-closed channel.
func startStdinReader() {
	stdinReaderOnce.Do(func() {
		go readStdinLines()
	})
}

func readStdinLines() {
	for {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			lines <- sc.Text()
		}
		// A too-long line makes Scan return false with ErrTooLong — the
		// old code treated ANY stop as EOF and silently exited the REPL,
		// killing the session over one oversized paste. Warn, restart the
		// scanner, and keep reading. (The oversized line's remainder may
		// arrive as garbage fragments — the model copes.)
		if err := sc.Err(); err != nil {
			fmt.Printf("\n(input error: %v — line dropped, still listening)\n> ", err)
			continue
		}
		close(lines) // real Ctrl+D / EOF
		return
	}
}

type termRW struct {
	io.Reader
	io.Writer
}

// keyWatchReader sits between the raw terminal and the line editor, fixing
// two byte-level realities the editor can't handle:
//
//  1. Ctrl+C (0x03): x/term treats it as io.EOF AND leaves its internal
//     line buffer inconsistent — a stray Ctrl+C would quit the agent (or
//     corrupt the editor). It's rewritten to Ctrl+U + Enter (kill line,
//     submit empty) and flagged, so ttyReadLine can reprompt cleanly.
//
//  2. SS3 cursor keys (ESC O A/B/C/D/H/F): terminals in application
//     cursor-key mode — common under Windows Terminal + zsh — send arrows
//     as ESC O A, but x/term only parses the CSI form ESC [ A. It swallows
//     "ESC O" as unknown and inserts a literal "A" into the line. SS3 is
//     translated to CSI here so history and cursor movement work in both
//     modes.
//
//  3. Soft newlines: Ctrl+J, Alt+Enter, and the common Shift+Enter sequences
//     insert a logical line break instead of submitting the prompt. x/term
//     has no such key, so the watcher turns the key into a normal line
//     boundary and lets the caller assemble the continuation lines.
//
// Sequences can split across reads (ESC in one read, "OA" in the next), so
// a partial trailing sequence is held back until the next read completes it.
type keyWatchReader struct {
	r       io.Reader
	cancel  cancelreader.CancelReader
	inPaste bool
	out     []byte // translated bytes ready to deliver
	hold    []byte // possible partial escape sequence awaiting more bytes
	skipLF  bool   // drop the LF half of a CRLF whose CR was already handled

	// boundaries records logical lines in the order their terminating bytes
	// were delivered to x/term. One raw Read can satisfy many ReadLine calls
	// from x/term's internal buffer, so one flag is not enough.
	boundaries []boundary

	// linePasted marks the current logical line as containing pasted data.
	// It is folded into the next boundary and reset for the following line.
	linePasted bool
}

type boundary struct {
	soft   bool
	pasted bool
	ctrlC  bool
}

// markBoundary records one logical line boundary. A line remains pasted
// when paste markers occurred anywhere in it, including a line that starts
// as a paste and continues with typed text.
func (k *keyWatchReader) markBoundary(soft bool) {
	k.markBoundaryCtrl(soft, false)
}

func (k *keyWatchReader) markBoundaryCtrl(soft, ctrlC bool) {
	pasted := k.linePasted || k.inPaste
	k.boundaries = append(k.boundaries, boundary{soft: soft, pasted: pasted, ctrlC: ctrlC})
	k.linePasted = k.inPaste
}

// nextBoundary consumes metadata for the next line returned by x/term.
func (k *keyWatchReader) nextBoundary() boundary {
	if len(k.boundaries) == 0 {
		return boundary{}
	}
	b := k.boundaries[0]
	k.boundaries = k.boundaries[1:]
	return b
}

func (k *keyWatchReader) Read(p []byte) (int, error) {
	for len(k.out) == 0 {
		buf := make([]byte, 512)
		n, err := k.r.Read(buf)
		if n > 0 {
			k.ingest(buf[:n])
		}
		if err != nil {
			// Stream ending: whatever was held back is all there will be.
			k.out = append(k.out, k.hold...)
			k.hold = nil
			if len(k.out) > 0 {
				break
			}
			return 0, err
		}
	}
	n := copy(p, k.out)
	k.out = k.out[n:]
	return n, nil
}

func (k *keyWatchReader) ingest(data []byte) {
	b := append(k.hold, data...)
	k.hold = nil
	for i := 0; i < len(b); i++ {
		c := b[i]
		if k.skipLF {
			k.skipLF = false
			if c == 0x0a {
				// The LF half of a CRLF boundary already recorded at CR.
				continue
			}
		}
		if k.inPaste {
			switch c {
			case 0x0d:
				k.markBoundary(true)
				k.out = append(k.out, '\r')
				k.skipLF = true
			case 0x0a:
				k.markBoundary(true)
				k.out = append(k.out, '\r')
			case 0x1b:
				if i+1 >= len(b) {
					k.hold = append(k.hold[:0], b[i:]...)
					return
				}
				if b[i+1] == '[' {
					seq, complete := consumeCSI(b[i:])
					if !complete {
						k.hold = append(k.hold[:0], b[i:]...)
						return
					}
					k.out = append(k.out, seq...)
					if string(seq) == pasteEnd {
						k.inPaste = false
					}
					i += len(seq) - 1
					continue
				}
				k.out = append(k.out, c)
			default:
				k.out = append(k.out, c)
			}
			continue
		}

		switch c {
		case 0x03:
			// x/term treats Ctrl+C as io.EOF. Kill the line and submit an
			// empty one instead; ttyReadSubmission turns this into a reprompt.
			k.markBoundaryCtrl(false, true)
			k.out = append(k.out, 0x15, '\r')
		case 0x0d:
			// Enter. A following LF is part of the same CRLF boundary.
			k.markBoundary(false)
			k.out = append(k.out, '\r')
			k.skipLF = true
		case 0x0a:
			// Ctrl+J is a portable soft newline on Unix terminals.
			k.markBoundary(true)
			k.out = append(k.out, '\r')
		case 0x1b:
			if i+1 >= len(b) {
				k.hold = append(k.hold[:0], b[i:]...)
				return
			}
			switch b[i+1] {
			case '\r', '\n':
				// Alt+Enter in terminals that send ESC before Enter.
				k.markBoundary(true)
				k.out = append(k.out, '\r')
				k.skipLF = b[i+1] == '\r'
				i++
			case 'O':
				if i+2 >= len(b) {
					k.hold = append(k.hold[:0], b[i:]...)
					return
				}
				if b[i+2] == 'M' {
					// Keypad/Alt Enter in application mode.
					k.markBoundary(true)
					k.out = append(k.out, '\r')
				} else {
					k.out = append(k.out, 0x1b, '[', b[i+2])
				}
				i += 2
			case '[':
				seq, complete := consumeCSI(b[i:])
				if !complete {
					k.hold = append(k.hold[:0], b[i:]...)
					return
				}
				switch string(seq) {
				case pasteStart:
					k.linePasted = true
					k.inPaste = true
					k.out = append(k.out, seq...)
				default:
					if enter, soft := enterSequence(seq); enter {
						k.markBoundary(soft)
						k.out = append(k.out, '\r')
					} else {
						k.out = append(k.out, seq...)
					}
				}
				i += len(seq) - 1
			default:
				k.out = append(k.out, c)
			}
		default:
			if c == 0 {
				// A NUL is also a paste-only marker on some terminals/PTYs.
				k.linePasted = true
			}
			k.out = append(k.out, c)
		}
	}
}

// consumeCSI returns one complete CSI sequence. If the final byte has not
// arrived, complete is false and the caller holds the bytes for the next read.
func consumeCSI(b []byte) (seq []byte, complete bool) {
	if len(b) < 2 || b[0] != 0x1b || b[1] != '[' {
		return nil, true
	}
	for i := 2; i < len(b); i++ {
		if b[i] >= 0x40 && b[i] <= 0x7e {
			return b[:i+1], true
		}
	}
	return nil, false
}

// enterSequence recognizes Enter in the extended key encodings: CSI 13u,
// CSI 13;mod u, CSI 27;mod;13 ~, and CSI 13;mod ~. Modified Enter inserts a
// soft newline; unmodified Enter remains the submit key.
func enterSequence(seq []byte) (enter, soft bool) {
	if len(seq) < 3 || seq[0] != 0x1b || seq[1] != '[' {
		return false, false
	}
	body := string(seq[2 : len(seq)-1])
	final := seq[len(seq)-1]
	fields := strings.Split(body, ";")
	switch final {
	case 'u':
		key := strings.Split(fields[0], ":")[0]
		if key != "13" {
			return false, false
		}
		if len(fields) == 1 {
			return true, false
		}
		return true, modifierValue(fields[1]) > 1
	case '~':
		if len(fields) == 3 && fields[0] == "27" && fields[2] == "13" {
			return true, modifierValue(fields[1]) > 1
		}
		if len(fields) == 2 && fields[0] == "13" {
			return true, modifierValue(fields[1]) > 1
		}
	}
	return false, false
}

func modifierValue(s string) int {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 1
	}
	return n
}

var uiWatch *keyWatchReader

// ---------- Persistent history ----------
//
// x/term's Terminal keeps history in memory; fileHistory implements its
// History interface backed by ~/.agent/history, so up-arrow recalls lines
// from previous sessions too. Only the newest maxHistory entries are kept.

const maxHistory = 500

type fileHistory struct {
	entries []string // oldest first
	path    string
}

func newFileHistory() *fileHistory {
	h := &fileHistory{}
	home, err := os.UserHomeDir()
	if err != nil {
		return h
	}
	h.path = filepath.Join(home, ".agent", "history")
	if data, err := os.ReadFile(h.path); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if l != "" {
				h.entries = append(h.entries, l)
			}
		}
		if len(h.entries) > maxHistory {
			h.entries = h.entries[len(h.entries)-maxHistory:]
		}
	}
	return h
}

// Add appends an entry (skipping blanks, immediate duplicates, and y/N
// confirmation answers — the editor feeds every submitted line here,
// including approval prompts) and persists best-effort. Multi-line entries
// are stored space-joined — the history file is line-oriented.
func (h *fileHistory) Add(entry string) {
	entry = strings.ReplaceAll(strings.TrimSpace(entry), "\n", " ")
	switch strings.ToLower(entry) {
	case "", "y", "n", "a", "yes", "no", "always":
		return
	}
	if len(h.entries) > 0 && h.entries[len(h.entries)-1] == entry {
		return
	}
	h.entries = append(h.entries, entry)
	if len(h.entries) > maxHistory {
		h.entries = h.entries[len(h.entries)-maxHistory:]
	}
	if h.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return
	}
	_ = os.Chmod(filepath.Dir(h.path), 0o700)
	_ = writeAtomicMode(h.path, []byte(strings.Join(h.entries, "\n")+"\n"), 0o600)
}

func (h *fileHistory) Len() int { return len(h.entries) }

// At returns the idx-th most recent entry (0 = newest), per x/term's contract.
func (h *fileHistory) At(idx int) string {
	if idx < 0 || idx >= len(h.entries) {
		return ""
	}
	return h.entries[len(h.entries)-1-idx]
}

// ---------- Tab completion ----------

// replCommands is completed at the start of a line; derived from the shared
// command registry so adding a command updates one table.
var (
	replCommandsOnce sync.Once
	replCommands     []string
)

// commandNamesForCompletion returns registered slash names. It reads the
// registry each time because custom commands load after startup.
func commandNamesForCompletion() []string {
	replCommandsOnce.Do(func() { replCommands = CommandNames(CapTerminal) })
	return append(append([]string(nil), replCommands...), customCommandNames()...)
}

func customCommandNames() []string {
	var out []string
	for _, cmd := range Commands() {
		if cmd.Custom {
			out = append(out, "/"+cmd.Name)
		}
	}
	return out
}

// completerRoot is the directory path completion resolves against (the
// working directory; set in main).
var completerRoot = "."

// completionCandidates returns the commands or paths that extend word.
// command selects slash-command candidates instead of filesystem paths.
func completionCandidates(word string, command bool) []string {
	var cands []string
	if command {
		for _, c := range commandNamesForCompletion() {
			if strings.HasPrefix(c, word) {
				cands = append(cands, c)
			}
		}
		return cands
	}
	pat := word
	if !filepath.IsAbs(pat) {
		pat = filepath.Join(completerRoot, pat)
	}
	matches, _ := filepath.Glob(pat + "*")
	for _, m := range matches {
		c := m
		if !filepath.IsAbs(word) {
			if rel, err := filepath.Rel(completerRoot, m); err == nil {
				c = rel
			}
		}
		if fi, err := os.Stat(m); err == nil && fi.IsDir() {
			c += string(filepath.Separator)
		}
		cands = append(cands, c)
	}
	return cands
}

// showCompletionChoices displays ambiguous completion candidates on their
// own line while the prompt is active. Writing through the shared terminal
// makes it erase the current prompt, print the choices, and repaint the same
// input line afterward.
func showCompletionChoices(cands []string) {
	text := strings.Join(cands, "  ")
	if w := core.TermWidth(); w > 0 {
		text = truncateCells(text, w)
	}
	if text == "" {
		return
	}
	if completionOutput != nil {
		_, _ = io.WriteString(completionOutput, text+"\n")
		return
	}
	if uiTerm == nil {
		return
	}
	_, _ = io.WriteString(uiTerm, text+"\n")
}

// completeLine applies one completion step. A second Tab on the same
// ambiguous word prints the candidates, matching shell behavior and
// avoiding a surprise dump while the user is still narrowing the prefix.
func completeLine(line string, pos int, key rune) (string, int, bool) {
	if key != '\t' || pos < 0 || pos > len(line) {
		return "", 0, false
	}
	head, tail := line[:pos], line[pos:]
	start := strings.LastIndexAny(head, " \t") + 1
	word := head[start:]
	if word == "" {
		completionArmed = false
		return "", 0, false
	}
	cands := completionCandidates(word, strings.HasPrefix(word, "/") && start == 0)
	if len(cands) == 0 && strings.HasPrefix(word, "/") && start == 0 && filepath.IsAbs(word) {
		// No command matches, but an absolute path can still be completed.
		cands = completionCandidates(word, false)
	}
	if len(cands) == 0 {
		completionArmed = false
		return "", 0, false
	}
	repl := cands[0]
	if len(cands) > 1 {
		repl = commonPrefix(cands)
		if repl == word {
			if completionArmed && completionWord == word {
				showCompletionChoices(cands)
				completionArmed = false
				return "", 0, false
			}
			completionArmed, completionWord = true, word
			return "", 0, false // first Tab only records the ambiguity
		}
	}
	completionArmed = false
	newHead := head[:start] + repl
	return newHead + tail, len(newHead), true
}

var completionArmed bool
var completionWord string

func commonPrefix(ss []string) string {
	p := ss[0]
	for _, s := range ss[1:] {
		for !strings.HasPrefix(s, p) {
			p = p[:len(p)-1]
			if p == "" {
				return ""
			}
		}
	}
	return p
}

// ttyReadLine reads one line through the shared line editor: raw mode on,
// prompt, read, raw mode off. A multi-line paste is assembled into one line.
// Ctrl+C clears and reprompts; Ctrl+D returns ok=false.
func ttyReadLine(prompt string) (string, bool) {
	ttyReadMu.Lock()
	defer ttyReadMu.Unlock()
	line, _, ok, canceled := ttyReadSubmission(prompt)
	if canceled {
		return "", false
	}
	return line, ok
}

func ttyReadSubmission(prompt string) (string, InputSource, bool, bool) {
	uiMu.Lock()
	defer uiMu.Unlock()
	fd := int(ttyIn.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		// Not actually a terminal after all — degrade to the channel path.
		fmt.Print(prompt)
		l, ok := <-lines
		return l, InputFromKeyboard, ok, false
	}
	defer func() { _ = term.Restore(fd, oldState) }()
	if uiTerm == nil {
		uiWatch = &keyWatchReader{r: ttyIn}
		if cr, crErr := cancelreader.NewReader(ttyIn); crErr == nil {
			uiWatch.r = cr
			uiWatch.cancel = cr
		}
		uiTerm = term.NewTerminal(termRW{uiWatch, ttyOut}, "")
		uiTerm.History = newFileHistory()          // up-arrow reaches previous sessions
		uiTerm.AutoCompleteCallback = completeLine // Tab: /commands and paths
	}
	uiTerm.SetPrompt(prompt)
	uiTerm.SetBracketedPasteMode(true)
	defer uiTerm.SetBracketedPasteMode(false)
	// Ask the terminal for NORMAL cursor keys (ESC[A) rather than
	// application mode (ESC O A) — shells often leave application mode set.
	// The watcher also translates SS3→CSI for terminals that ignore this.
	_, _ = fmt.Fprint(ttyOut, "\x1b[?1l")

	// x/term retains typed-ahead bytes (and possibly complete lines) in its
	// private buffer after ReadLine returns. Their boundary metadata still
	// belongs to the next prompt. Only per-prompt completion state is reset.
	completionArmed = false
	completionWord = ""
	if uiWatch.cancel != nil {
		cr := uiWatch.cancel
		setActiveTTYReadCancel(func() { cr.Cancel() })
		defer clearActiveTTYReadCancel()
	}
	var lines []string
	sawPaste := false
	sawSoftNewline := false
	for {
		line, err := uiTerm.ReadLine()
		if err != nil && err != term.ErrPasteIndicator {
			if uiWatch.cancel != nil && errors.Is(err, cancelreader.ErrCanceled) {
				// The reader stays canceled after Cancel(). Recreate the editor
				// state on the next prompt; history is persisted to disk.
				_ = uiWatch.cancel.Close()
				uiTerm = nil
				uiWatch = nil
				return "", InputFromKeyboard, false, true
			}
			return "", InputFromKeyboard, false, false // io.EOF: Ctrl+D
		}
		b := uiWatch.nextBoundary()
		if b.ctrlC {
			lastCtrlC = true
			return "", InputFromKeyboard, true, false // Ctrl+C: line was killed, submit empty — reprompt
		}
		lines = append(lines, line)
		sawPaste = sawPaste || b.pasted
		sawSoftNewline = sawSoftNewline || b.soft
		if !b.soft {
			break
		}
		uiTerm.SetPrompt("… ")
	}
	text := strings.Join(lines, "\n")
	source := InputFromKeyboard
	if sawPaste {
		source = InputFromPaste
	} else if sawSoftNewline || len(lines) > 1 {
		source = InputFromMultiline
	}
	lastCtrlC = false
	return text, source, true, false
}

// lastCtrlC is set by ttyReadLine when the returned (empty) line was the
// result of Ctrl+C rather than a bare Enter. readInput uses it for the
// double-press-to-quit convention.
var lastCtrlC bool

// askLine is the single entry point for mid-turn confirmations (run_command,
// fetch_url): print/echo the prompt, read one answer line on whichever input
// path is active.
func askLine(prompt string) (string, bool) {
	if useTTY() {
		return ttyReadLine(prompt)
	}
	fmt.Print(prompt)
	l, ok := <-lines
	return strings.TrimSpace(l), ok
}

// ---------- Terminal polish (colors + spinner) ----------

// useColor: ANSI styling only when stdout is a real terminal and the user
// hasn't opted out via NO_COLOR.

// A little personality while the model works, Claude Code style.
var thinkingLabels = []string{
	"Thinking", "Pondering", "Exploring", "Percolating", "Noodling",
	"Brewing", "Scheming", "Ruminating", "Cogitating", "Marinating",
}

// spinner renders an animated status line ("⠹ Pondering… (12s)") that erases
// itself the moment real output starts. No-op when output isn't a terminal.
type spinner struct {
	once  sync.Once
	stop  chan struct{}
	done  chan struct{}
	mu    sync.Mutex
	label string
}

// SetLabel updates the spinner's status text in place — used to surface
// otherwise-silent activity, like a model generating a long tool call.
func (s *spinner) SetLabel(l string) {
	s.mu.Lock()
	s.label = l
	s.mu.Unlock()
}

// Each style cycles IN ORDER; the order creates the motion. A style is
// picked at random per turn for variety — the frames within it are never
// shuffled. Single-width glyphs only, so the label never shifts columns.
var spinnerStyles = [][]rune{
	[]rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"), // braille rotate
	[]rune("⣾⣽⣻⢿⡿⣟⣯⣷"),   // braille pulse
	[]rune("◐◓◑◒"),       // quarter circle
	[]rune("▖▘▝▗"),       // corner hop
	[]rune("┤┘┴└├┌┬┐"),   // box spin
	[]rune("⢹⢺⢼⣸⣇⡧⡗⡏"),   // braille orbit
	[]rune(".oO@*"),      // ascii pop
}

func startSpinner(label string) *spinner {
	s := &spinner{stop: make(chan struct{}), done: make(chan struct{}), label: label}
	if !useColor {
		close(s.done)
		return s
	}
	go func() {
		frames := spinnerStyles[rand.Intn(len(spinnerStyles))]
		start := time.Now()
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		i := 0
		for {
			select {
			case <-s.stop:
				emitClear("spinner") // erase the status line
				close(s.done)
				return
			case <-t.C:
				s.mu.Lock()
				l := s.label
				s.mu.Unlock()
				emitOverwrite("spinner",
					fmt.Sprintf("%c %s… (%ds)", frames[i%len(frames)], l, int(time.Since(start).Seconds())),
					cDim)
				i++
			}
		}
	}()
	return s
}

// Stop is idempotent and safe to call from the token callback and again
// after the request completes.
func (s *spinner) Stop() {
	s.once.Do(func() {
		if !useColor {
			return
		}
		close(s.stop)
		<-s.done
	})
}
func preview(s string) string {
	const maxRunes = 160
	if truncated := cutRunes(s, maxRunes); truncated != s {
		return truncated + fmt.Sprintf("... (%d chars)", utf8.RuneCountInString(s))
	}
	return s
}

// ---------- Bracketed paste ----------
//
// On the TTY path the line editor manages paste mode itself. These marker
// constants serve the CHANNEL path: input piped through something that
// preserved the markers still assembles into one message.

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// readInput reads one user message from the active frontend. TTY uses the
// line editor; non-TTY reads the scanner channel. Paste payloads and
// multiline blocks keep their bytes and are never mistaken for commands.
func readInput(ctx context.Context, prompt ...string) (InputSubmission, bool) {
	inputPrompt := "> "
	if len(prompt) > 0 && prompt[0] != "" {
		inputPrompt = prompt[0]
	}
	if useTTY() {
		ttyReadMu.Lock()
		defer ttyReadMu.Unlock()
		var ctrlCAt time.Time
		for {
			line, source, ok, canceled := ttyReadSubmission(inputPrompt)
			if canceled {
				if ctx.Err() != nil {
					return InputSubmission{}, false
				}
				if q := core.DrainBrowserSubmission(); q != "" {
					return InputSubmission{Text: q, Source: InputFromBrowser}, true
				}
				continue
			}
			if q := core.DrainBrowserSubmission(); q != "" {
				return InputSubmission{Text: q, Source: InputFromBrowser}, true
			}
			if !ok {
				return InputSubmission{}, false
			}
			if lastCtrlC {
				if time.Since(ctrlCAt) < 2*time.Second {
					return InputSubmission{}, false
				}
				ctrlCAt = time.Now()
				fmt.Println(tint(cDim, "(Ctrl+C again to quit — or Ctrl+D)"))
				continue
			}
			if line == "" {
				return InputSubmission{}, true
			}
			if source == InputFromPaste || !strings.HasPrefix(line, `"""`) {
				return InputSubmission{Text: line, Source: source}, true
			}
			var parts []string
			if len(line) > 3 {
				parts = append(parts, strings.TrimPrefix(line[3:], " "))
			}
			fmt.Println(`(multi-line mode — end with """ on its own line; tip: pasting works directly at the > prompt)`)
			for {
				l, _, lineOK, lineCanceled := ttyReadSubmission("… ")
				if lineCanceled {
					return InputSubmission{}, false
				}
				if !lineOK || l == `"""` {
					break
				}
				parts = append(parts, l)
			}
			return InputSubmission{Text: strings.Join(parts, "\n"), Source: InputFromMultiline}, true
		}
	}

	// Non-TTY has no line editor to interrupt, so the browser queue can be
	// selected directly alongside scanner input.
	fmt.Print("> ")
	select {
	case <-ctx.Done():
		return InputSubmission{}, false
	case q := <-core.BrowserSubmissions:
		return InputSubmission{Text: q, Source: InputFromBrowser}, true
	case line, ok := <-lines:
		if !ok {
			return InputSubmission{}, false
		}
		return readChannelSubmission(line)
	}
}

// readChannelSubmission handles one already-scanned non-TTY line, including
// bracketed-paste markers and a `"""` block.
func readChannelSubmission(line string) (InputSubmission, bool) {
	if i := strings.Index(line, pasteStart); i != -1 {
		var b strings.Builder
		b.WriteString(line[:i])
		rest := line[i+len(pasteStart):]
		for {
			if j := strings.Index(rest, pasteEnd); j != -1 {
				b.WriteString(rest[:j])
				b.WriteString(rest[j+len(pasteEnd):])
				return InputSubmission{Text: b.String(), Source: InputFromPaste}, true
			}
			b.WriteString(rest + "\n")
			l, ok := <-lines
			if !ok {
				return InputSubmission{Text: b.String(), Source: InputFromPaste}, true
			}
			rest = l
		}
	}
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, `"""`) {
		return InputSubmission{Text: line, Source: InputFromKeyboard}, true
	}
	var parts []string
	if len(trimmed) > 3 {
		parts = append(parts, strings.TrimPrefix(trimmed[3:], " "))
	}
	fmt.Println(`(multi-line mode — end with """ on its own line)`)
	for l := range lines {
		if strings.TrimSpace(l) == `"""` {
			return InputSubmission{Text: strings.Join(parts, "\n"), Source: InputFromMultiline}, true
		}
		parts = append(parts, l)
	}
	return InputSubmission{Text: strings.Join(parts, "\n"), Source: InputFromMultiline}, true
}

// waitForInput reads an idle REPL submission. A browser submission wakes the
// blocked TTY read first, then the broker returns that queued prompt. The
// prompt is threaded through to the line editor so live session status stays
// on the input line rather than in a separate pre-prompt status row.
func waitForInput(ctx context.Context, prompt ...string) (InputSubmission, bool) {
	// A prior cancellation may have observed no active reader. Clear that
	// stale marker so it cannot cancel this fresh prompt.
	clearActiveTTYReadCancel()
	if ctx.Err() != nil {
		return InputSubmission{}, false
	}
	// Drain a stale wake left by a previous queue drain. Ordering matters:
	// check the queue both before and after draining so a producer racing
	// either step cannot lose its notification.
	if q := core.DrainBrowserSubmission(); q != "" {
		return InputSubmission{Text: q, Source: InputFromBrowser}, true
	}
	select {
	case <-core.BrowserSubmissionWake():
	default:
	}
	if q := core.DrainBrowserSubmission(); q != "" {
		return InputSubmission{Text: q, Source: InputFromBrowser}, true
	}

	// One listener covers the entire read attempt, including every retry
	// after a canceled prompt. It exits when this function returns.
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				cancelActiveTTYRead()
				return
			case <-core.BrowserSubmissionWake():
				cancelActiveTTYRead()
			}
		}
	}()
	return readInput(ctx, prompt...)
}
