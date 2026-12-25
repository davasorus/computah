package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
)

func TestTUIEnterWhileBusyQueuesPrompt(t *testing.T) {
	_, submitted := submitCollector(t)
	m := newTUIModel(func(s string) { submitted <- s }, nil, nil)
	m.width, m.height = 100, 30
	m.busy = true
	m.input.SetValue("next question")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if m.input.Value() != "" {
		t.Fatalf("Enter while busy must not insert a newline; composer=%q", m.input.Value())
	}
	if len(m.userQueued) != 1 || m.userQueued[0].text != "next question" {
		t.Fatalf("queued input = %+v", m.userQueued)
	}
	select {
	case got := <-submitted:
		t.Fatalf("queued prompt started while busy: %q", got)
	default:
	}
	m.busy = false
	m.drainQueues()
	select {
	case got := <-submitted:
		if got != "next question" {
			t.Fatalf("queued prompt = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("queued prompt did not start")
	}
}

func TestTUIQueuedPasteRemainsLiteral(t *testing.T) {
	submitted := make(chan string, 1)
	m := newTUIModel(func(s string) { submitted <- s }, nil, nil)
	m.width, m.height = 100, 30
	m.busy = true
	m.input.SetValue("typed")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/compact"), Paste: true})
	m = updated.(*tuiModel)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if len(m.userQueued) != 1 || m.userQueued[0].source != agent.InputFromPaste {
		t.Fatalf("queued paste source = %+v", m.userQueued)
	}
	m.busy = false
	m.drainQueues()
	select {
	case got := <-submitted:
		if got != "typed/compact" {
			t.Fatalf("queued literal prompt = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("queued literal prompt did not start")
	}
}

func TestTUIStatusOverwriteDoesNotTouchTranscript(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.lines = []string{"existing"}
	m.reflow()
	before := m.vp.LineCount()
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "spinner", Text: "working"})
	if len(m.lines) != 1 || m.lines[0] != "existing" {
		t.Fatalf("status-only overwrite entered transcript: %v", m.lines)
	}
	if m.statusText != "working" {
		t.Fatalf("status text = %q", m.statusText)
	}
	m.applyEvent(core.Event{Kind: core.EvOverwrite, Key: "spinner", Meta: map[string]string{"clear": "1"}})
	if m.statusText != "" {
		t.Fatalf("status text did not clear: %q", m.statusText)
	}
	if m.vp.LineCount() != before {
		t.Fatalf("status overwrite changed viewport line count: %d -> %d", before, m.vp.LineCount())
	}
}

func TestTUIIncrementalTailRenderingStaysConsistent(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.applySize()
	for i := 0; i < 50; i++ {
		m.applyEvent(core.Event{Kind: core.EvAssistant, Text: strings.Repeat("word ", 10)})
	}
	m.appendLine("tail line")
	m.reflow()
	var joined strings.Builder
	for _, line := range m.vp.lines {
		joined.WriteString(line)
		joined.WriteByte('\n')
	}
	if !strings.Contains(joined.String(), "tail line") {
		t.Fatalf("tail line missing after full reflow: %q", joined.String())
	}
	count := len(m.vp.lines)
	m.applyEvent(core.Event{Kind: core.EvAssistant, Text: "new tail"})
	if m.vp.LineCount() < count {
		t.Fatalf("viewport shrank during tail update: %d -> %d", count, m.vp.LineCount())
	}
}

func TestTranscriptViewportUpdateAndScrolling(t *testing.T) {
	v := newTranscriptViewport(20, 3)
	v.SetContent("one\ntwo\nthree\nfour\nfive")
	if !v.AtTop() || v.AtBottom() {
		t.Fatal("new content should start at the top")
	}
	v.GotoBottom()
	if !v.AtBottom() || v.VisibleLineCount() != 3 {
		t.Fatalf("bottom view = offset %d, visible %d", v.YOffset, v.VisibleLineCount())
	}
	v.ScrollUp(1)
	if v.YOffset != 1 {
		t.Fatalf("ScrollUp offset = %d, want 1", v.YOffset)
	}
	v.HalfPageDown()
	if v.YOffset != 2 {
		t.Fatalf("HalfPageDown offset = %d, want 2", v.YOffset)
	}
	v.PageUp()
	if !v.AtTop() {
		t.Fatal("PageUp did not reach the top")
	}
	v.PageDown()
	if !v.AtBottom() {
		t.Fatal("PageDown did not reach the bottom")
	}
	updated, _ := v.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	if !updated.AtTop() {
		t.Fatal("Update(pgup) did not scroll")
	}
	updated, _ = v.Update(tea.KeyMsg{Type: tea.KeyEnd})
	if !updated.AtBottom() {
		t.Fatal("Update(end) did not scroll")
	}
	updated, _ = v.Update(tea.KeyMsg{Type: tea.KeyUp})
	if updated.YOffset == v.YOffset {
		t.Fatal("Update(up) did not scroll")
	}
}

func TestTranscriptViewportReplaceRange(t *testing.T) {
	v := newTranscriptViewport(20, 10)
	v.SetLines([]string{"a", "b", "c"})
	v.AppendLines([]string{"d", "e"})
	if v.LineCount() != 5 {
		t.Fatalf("AppendLines count = %d", v.LineCount())
	}
	v.ReplaceRange(1, 2, []string{"B", "C", "D"})
	got := strings.Join(v.lines, "")
	if got != "aBCDde" {
		t.Fatalf("ReplaceRange result = %q", got)
	}
	v.ReplaceRange(-1, 0, []string{"x"})
	if strings.Join(v.lines, "") != "aBCDde" {
		t.Fatal("invalid range must not change lines")
	}
}

func TestComposerCursorOffsetAndCompletion(t *testing.T) {
	value := "first line\nsecond héllo"
	line := 1
	info := textareaLineInfo(t, value, line)
	offset := composerCursorOffset(value, line, info)
	if offset != len(value) {
		t.Fatalf("offset = %d, want %d", offset, len(value))
	}
	m := newTUIModel(func(string) {}, nil, nil)
	m.input.SetValue(value)
	m.input.CursorEnd()
	setComposerCursor(&m.input, value, len("first"))
	if m.input.Line() != 0 {
		t.Fatalf("cursor line = %d, want 0", m.input.Line())
	}
}

func textareaLineInfo(t *testing.T, value string, line int) (info textarea.LineInfo) {
	t.Helper()
	m := newTUIModel(func(string) {}, nil, nil)
	m.input.SetValue(value)
	for m.input.Line() < line {
		m.input.CursorDown()
	}
	return m.input.LineInfo()
}

func TestTUITabShowsAmbiguousCompletionChoices(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.input.SetValue("/co")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(*tuiModel)
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "/commit") || !strings.Contains(joined, "/compact") {
		t.Fatalf("ambiguous completion choices not shown: %q", joined)
	}
}
