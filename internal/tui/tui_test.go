package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestTUIApplyEventBuildsTranscript(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.applyEvent(core.Event{Kind: core.EvUser, Text: "hi"}) // user events aren't added by applyEvent (added on submit)
	m.applyEvent(core.Event{Kind: core.EvToolCall, Tool: "read_file", Text: `{"path":"x"}`})
	m.applyEvent(core.Event{Kind: core.EvAssistant, Text: "line one"})
	m.applyEvent(core.Event{Kind: core.EvAssistant, Text: "line two"})
	m.applyEvent(core.Event{Kind: core.EvError, Text: "boom"})

	joined := strings.Join(m.lines, "|")
	if !strings.Contains(joined, "read_file") {
		t.Fatalf("tool call missing from transcript: %q", joined)
	}
	if !strings.Contains(joined, "boom") {
		t.Fatalf("error missing: %q", joined)
	}
	// Consecutive assistant lines coalesce into one entry.
	asstCount := 0
	for _, l := range m.lines {
		if strings.HasPrefix(l, "\x00asst") {
			asstCount++
		}
	}
	if asstCount != 1 {
		t.Fatalf("assistant lines should coalesce into 1 entry, got %d", asstCount)
	}
}

// TestTUIOverwriteReplacesInPlace verifies EvOverwrite updates the SAME
// transcript line on repeat keys (no scrolling duplicates) and Meta["clear"]
// removes it entirely.
func TestTUIOverwriteReplacesInPlace(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.applyEvent(core.Event{Kind: core.EvLine, Text: "before"})
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "spinner", Text: "thinking…"})
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "spinner", Text: "thinking harder…"})

	owCount := 0
	var lastBody string
	for _, l := range m.lines {
		if body, ok := cutOverwritePrefix(l); ok {
			owCount++
			lastBody = body
		}
	}
	if owCount != 1 {
		t.Fatalf("repeated overwrite with the same key should replace, not append; got %d overwrite lines", owCount)
	}
	if !strings.Contains(lastBody, "thinking harder") {
		t.Fatalf("overwrite line should hold the latest text, got %q", lastBody)
	}
	if len(m.lines) != 2 { // "before" + the one overwrite line
		t.Fatalf("expected 2 transcript lines (before + overwrite), got %d: %v", len(m.lines), m.lines)
	}

	// Clear removes the line entirely.
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "spinner", Meta: map[string]string{"clear": "1"}})
	for _, l := range m.lines {
		if _, ok := cutOverwritePrefix(l); ok {
			t.Fatalf("clear should remove the overwrite line, still present: %v", m.lines)
		}
	}
	if len(m.lines) != 1 {
		t.Fatalf("expected only 'before' to remain after clear, got %v", m.lines)
	}

	// A clear for a key with no prior line is a no-op, not a crash.
	before := len(m.lines)
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "never-opened", Meta: map[string]string{"clear": "1"}})
	if len(m.lines) != before {
		t.Fatalf("clear with no matching line should be a no-op, lines changed: %v", m.lines)
	}
}

func TestTUIThinkingUpdatesIndicator(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.applyEvent(core.Event{Kind: core.EvThinking, Text: "thinking (~500 tokens)"})
	if m.thinking != "thinking (~500 tokens)" {
		t.Fatalf("thinking indicator not set: %q", m.thinking)
	}
}

func TestTUIEnterSubmitsAndDisablesInput(t *testing.T) {
	submitted := make(chan string, 1)
	m := newTUIModel(func(s string) { submitted <- s }, nil, nil)
	m.width, m.height = 100, 30 // so Update doesn't divide by zero on sizes
	m.input.SetValue("do the thing")
	// Simulate Enter.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm := updated.(*tuiModel)
	if !nm.busy {
		t.Fatal("model should be busy after submit")
	}
	if nm.input.Value() != "" {
		t.Fatalf("input should reset after submit, got %q", nm.input.Value())
	}
	// submit runs in a goroutine; wait for it so the -race detector sees a
	// proper happens-before on the callback's write.
	select {
	case got := <-submitted:
		if got != "do the thing" {
			t.Fatalf("submit callback got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("submit callback was not invoked")
	}
}

func TestTUIInteractorRoutesQuestions(t *testing.T) {
	_, stop := agent.EnsureRuntime()
	t.Cleanup(stop)
	m := newTUIModel(func(string) {}, nil, nil)
	requests := make(chan interactionRequestMsg, 3)
	oldSender := turnSender
	turnSender = func(msg tea.Msg) {
		req, ok := msg.(interactionRequestMsg)
		if !ok {
			t.Fatalf("unexpected message %T", msg)
		}
		requests <- req
	}
	t.Cleanup(func() { turnSender = oldSender })
	in := &tuiInteractor{send: func(req interactionRequestMsg) { turnSender(req) }}

	type result struct {
		text string
		ok   bool
	}
	textDone := make(chan result, 1)
	go func() {
		text, ok := in.Text(context.Background(), "subject line: ")
		textDone <- result{text: text, ok: ok}
	}()
	req := <-requests
	m.interaction = &req
	m.appendLine("prompt")
	m.input.SetValue("fix: the bug")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm := updated.(*tuiModel)
	if nm.input.Value() != "" {
		t.Fatalf("input should reset after answer, got %q", nm.input.Value())
	}
	select {
	case got := <-textDone:
		if !got.ok || got.text != "fix: the bug" {
			t.Fatalf("text answer = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("text interaction did not resolve")
	}
	if nm.interaction != nil {
		t.Fatal("interaction should clear after an answer")
	}

	confirmDone := make(chan bool, 1)
	go func() { confirmDone <- in.Confirm(context.Background(), "continue? [y/N]") }()
	req = <-requests
	m.interaction = &req
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	nm = updated.(*tuiModel)
	select {
	case got := <-confirmDone:
		if !got {
			t.Fatal("confirm answer should be true")
		}
	case <-time.After(time.Second):
		t.Fatal("confirm interaction did not resolve")
	}
	if nm.interaction != nil {
		t.Fatal("confirm interaction should clear")
	}
}

func TestTUIQuitKeys(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c should return a quit command")
	}
}

func TestTUIHistoryRecall(t *testing.T) {
	h := &tuiHistory{}
	h.add("first")
	h.add("second")
	h.add("third")
	// up from a fresh draft walks backwards
	if got := h.up("draft"); got != "third" {
		t.Fatalf("up1=%q want third", got)
	}
	if got := h.up(""); got != "second" {
		t.Fatalf("up2=%q want second", got)
	}
	if got := h.up(""); got != "first" {
		t.Fatalf("up3=%q want first", got)
	}
	if got := h.up(""); got != "first" {
		t.Fatalf("up past oldest should stay: %q", got)
	}
	// down walks forward and restores the stashed draft at the end
	h.down() // second
	h.down() // third
	if got := h.down(); got != "draft" {
		t.Fatalf("down past newest should restore draft, got %q", got)
	}
}

func TestTUIHistorySkipsDuplicates(t *testing.T) {
	h := &tuiHistory{}
	h.add("x")
	h.add("x")
	if len(h.entries) != 1 {
		t.Fatalf("immediate dup should be skipped: %v", h.entries)
	}
	h.add("")
	if len(h.entries) != 1 {
		t.Fatalf("blank should be skipped: %v", h.entries)
	}
}

func TestClassifyInput(t *testing.T) {
	cases := []struct {
		in   string
		kind agent.InputKind
		arg  string
	}{
		{"hello world", agent.InputPrompt, "hello world"},
		{"!ls -la", agent.InputShell, "ls -la"},
		{"@main.go", agent.InputFile, "main.go"},
		{"/stats", agent.InputCommand, "/stats"},
		{"   ", agent.InputBlank, ""},
		{"", agent.InputBlank, ""},
	}
	for _, c := range cases {
		k, a := agent.ClassifyInput(c.in)
		if k != c.kind || a != c.arg {
			t.Fatalf("classify(%q)=(%d,%q) want (%d,%q)", c.in, k, a, c.kind, c.arg)
		}
	}
}

func TestMultilineToggle(t *testing.T) {
	if !isMultilineToggle(`"""`) {
		t.Fatal(`""" should toggle multiline`)
	}
	if !isMultilineToggle(`  """  `) {
		t.Fatal("whitespace-padded triple-quote should toggle")
	}
	if isMultilineToggle(`""" and more`) {
		t.Fatal("triple-quote with trailing text is not a toggle")
	}
	if isMultilineToggle("normal line") {
		t.Fatal("normal line is not a toggle")
	}
}

func TestTUIBrowserPromptStartsTurn(t *testing.T) {
	submitted := make(chan string, 2)
	m := newTUIModel(func(s string) { submitted <- s }, nil, nil)
	m.width, m.height = 100, 30
	updated, _ := m.Update(browserPromptMsg{text: "prompt from browser"})
	nm := updated.(*tuiModel)
	if !nm.busy {
		t.Fatal("browser prompt should start a turn (busy=true)")
	}
	// Wait for the first turn's callback so the -race detector sees a proper
	// happens-before on the write.
	select {
	case got := <-submitted:
		if got != "prompt from browser" {
			t.Fatalf("first submit got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first browser prompt did not start a turn")
	}
	// A browser prompt while busy is queued and starts after the active turn.
	updated2, _ := nm.Update(browserPromptMsg{text: "second while busy"})
	nm2 := updated2.(*tuiModel)
	if !nm2.busy {
		t.Fatal("should still be busy")
	}
	if len(nm2.browserQueued) != 1 || nm2.browserQueued[0] != "second while busy" {
		t.Fatalf("busy browser prompt should be queued, got %v", nm2.browserQueued)
	}
	updated3, _ := nm2.Update(turnDoneMsg{})
	nm3 := updated3.(*tuiModel)
	select {
	case got := <-submitted:
		if got != "second while busy" {
			t.Fatalf("queued submit got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued browser prompt did not start after the turn completed")
	}
	if !nm3.busy {
		t.Fatal("queued browser prompt should start a new turn")
	}
	if len(nm3.browserQueued) != 0 {
		t.Fatalf("queue should be empty after draining, got %v", nm3.browserQueued)
	}
}

func TestTUILayoutFitsTerminal(t *testing.T) {
	for _, size := range []struct{ w, h int }{
		{120, 40}, {80, 24}, {79, 20}, {40, 10}, {20, 5}, {10, 3}, {10, 2}, {10, 1},
	} {
		m := newTUIModel(func(string) {}, nil, nil)
		m.width, m.height = size.w, size.h
		m.applySize()
		m.lines = []string{
			"\x00asst" + strings.Repeat("assistant output ", 20),
			"\x00raw+added\n-removed\n@@ -1 +1 @@",
		}
		m.thinking = "working on a very long task description that would overflow"
		m.todos = []agent.TodoItem{{Text: "one"}, {Text: strings.Repeat("long todo ", 10)}}
		m.input.SetValue(strings.Repeat("typed ", 30))
		m.applySize()
		view := m.View()
		if got := lipgloss.Height(view); got > size.h {
			t.Fatalf("%dx%d: frame height %d exceeds terminal: %q", size.w, size.h, got, view)
		}
		for i, line := range strings.Split(view, "\n") {
			if got := lipgloss.Width(line); got > size.w {
				t.Fatalf("%dx%d: line %d width %d exceeds terminal", size.w, size.h, i, got)
			}
		}
		if strings.Contains(view, "[2m") || strings.Contains(view, "[0m") {
			t.Fatalf("%dx%d: literal ANSI escape in frame: %q", size.w, size.h, view)
		}
	}
}

func TestTUIResizeDebounces(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	updated, cmd := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(*tuiModel)
	if cmd != nil || !m.sized {
		t.Fatal("first resize must commit immediately without a debounce command")
	}
	updated, cmd = m.Update(tea.WindowSizeMsg{Width: 90, Height: 25})
	m = updated.(*tuiModel)
	if cmd == nil || !m.resizePending {
		t.Fatal("subsequent resize must be debounced")
	}
	gen := m.resizeGen
	updated, _ = m.Update(resizeMsg{gen: gen - 1})
	m = updated.(*tuiModel)
	if !m.resizePending {
		t.Fatal("stale resize must not commit")
	}
	updated, _ = m.Update(resizeMsg{gen: gen})
	m = updated.(*tuiModel)
	if m.resizePending {
		t.Fatal("current resize should commit")
	}
	if m.vp.Width != 58 || m.vp.Height != 22 {
		t.Fatalf("geometry after resize = %dx%d, want 58x22", m.vp.Width, m.vp.Height)
	}
}

func TestTUIReflowCachesUnchangedAssistantBlocks(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.applySize()
	m.lines = []string{"\x00asst# Heading", "stable line"}
	m.reflow()
	first := m.blockCache[0]
	sig := m.blockSig[0]
	if first == "" || sig == "" {
		t.Fatal("assistant block should be cached")
	}
	m.lines[1] = "stable line changed"
	m.reflow()
	if m.blockSig[0] != sig || m.blockCache[0] != first {
		t.Fatal("unchanged assistant block must reuse its cached rendering")
	}
	m.lines[0] += "\nmore"
	m.reflow()
	if m.blockCache[0] == first {
		t.Fatal("changed assistant block must re-render")
	}
}

func TestTUIInputGrowsAndShrinksWithTyping(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 40, 12
	m.applySize()
	if got := m.input.Height(); got != 1 {
		t.Fatalf("initial input height = %d, want 1", got)
	}
	initialVPHeight := m.vp.Height

	long := strings.Repeat("word ", 30)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(long)})
	m = updated.(*tuiModel)
	if got := m.input.Height(); got <= 1 {
		t.Fatalf("input did not grow while typing: height=%d value=%q", got, m.input.Value())
	}
	if m.vp.Height >= initialVPHeight {
		t.Fatalf("transcript viewport did not yield space to composer: vp=%d initial=%d", m.vp.Height, initialVPHeight)
	}

	// Clear the wrapped value through the normal update path. One backspace
	// would leave the same long value in place, so it must stay multi-row.
	m.input.SetValue("")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" ")})
	m = updated.(*tuiModel)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = updated.(*tuiModel)
	if got := m.input.Height(); got != 1 {
		t.Fatalf("input did not shrink after clearing wrapped text: height=%d value=%q", got, m.input.Value())
	}

	m.input.SetValue("line one\nline two\nline three")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" ")})
	m = updated.(*tuiModel)
	if got := m.input.Height(); got != 3 {
		t.Fatalf("multiline input height = %d, want 3", got)
	}
}

func TestTUIInputHeightAccountsForPromptAndWideRunes(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 12, 10
	m.applySize()
	// The prompt consumes part of the textarea width; a raw width division
	// would undercount wrapped rows and leave the frame one row too tall.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("你好世界你好世界")})
	m = updated.(*tuiModel)
	if got := m.input.Height(); got < 2 {
		t.Fatalf("wide input did not wrap: height=%d width=%d", got, m.input.Width())
	}
	if view := m.View(); lipgloss.Height(view) > m.height {
		t.Fatalf("frame height %d exceeds terminal %d:\n%s", lipgloss.Height(view), m.height, view)
	}
}
