package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"

	tea "github.com/charmbracelet/bubbletea"
)

// submitCollector drives the TUI without an owner so submitted prompt text is
// observable. Shell, file, and command callbacks fail the test if a literal
// paste or multiline payload is mistaken for an executable prefix.
func submitCollector(t *testing.T) (*tuiModel, chan string) {
	t.Helper()
	submitted := make(chan string, 4)
	m := newTUIModel(func(s string) { submitted <- s }, nil, nil)
	m.width, m.height = 100, 30
	m.onShell = func(string) { t.Error("shell command executed for literal input") }
	m.onFile = func(string) { t.Error("file attachment executed for literal input") }
	m.onCommand = func(string) { t.Error("slash command executed for literal input") }
	return m, submitted
}

func waitSubmitted(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("prompt was not submitted")
		return ""
	}
}

func TestTUIPastedPrefixesStayLiteral(t *testing.T) {
	for _, input := range []string{
		"!rm -rf /tmp/example",
		"@secrets.env",
		"/compact",
		"  /ctx v1  ",
	} {
		t.Run(input, func(t *testing.T) {
			m, submitted := submitCollector(t)
			updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(input), Paste: true})
			m = updated.(*tuiModel)
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			nm := updated.(*tuiModel)
			if !nm.busy {
				t.Fatal("literal paste should start a prompt turn")
			}
			if got := waitSubmitted(t, submitted); got != input {
				t.Fatalf("submitted %q, want exact paste %q", got, input)
			}
		})
	}
}

func TestTUIPastedMultilinePreservesWhitespace(t *testing.T) {
	m, submitted := submitCollector(t)
	const input = "  first line  \n\tsecond line\t\n/not-a-command  "
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(input), Paste: true})
	m = updated.(*tuiModel)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm := updated.(*tuiModel)
	if !nm.busy {
		t.Fatal("multiline paste should start a prompt turn")
	}
	if got := waitSubmitted(t, submitted); got != input {
		t.Fatalf("submitted %q, want exact multiline paste %q", got, input)
	}
}

func TestTUIPasteAfterTypedTextPreservesPrefix(t *testing.T) {
	m, submitted := submitCollector(t)
	m.input.SetValue("typed prefix: ")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("!literal"), Paste: true})
	m = updated.(*tuiModel)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if !m.busy {
		t.Fatal("combined typed/pasted input should start a prompt")
	}
	if got, want := waitSubmitted(t, submitted), "typed prefix: !literal"; got != want {
		t.Fatalf("submitted %q, want %q", got, want)
	}
}

func TestTUIMultilineBlockPreservesWhitespace(t *testing.T) {
	m, submitted := submitCollector(t)
	m.input.SetValue(`"""`)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if !m.mlOn {
		t.Fatal("triple quote should open multiline mode")
	}
	for _, line := range []string{"  first line  ", "    second line    ", "/still-literal"} {
		m.input.SetValue(line)
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(*tuiModel)
	}
	m.input.SetValue(`"""`)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if m.mlOn {
		t.Fatal("triple quote should close multiline mode")
	}
	want := "  first line  \n    second line    \n/still-literal"
	if got := waitSubmitted(t, submitted); got != want {
		t.Fatalf("submitted %q, want exact multiline payload %q", got, want)
	}
}

func TestTUIShiftEnterKeepsPasteSource(t *testing.T) {
	m, submitted := submitCollector(t)
	m.pasted = true
	m.pasteRaw = "!echo literal"
	m.pasteSnapshot = "!echo literal"
	m.input.SetValue("!echo literal")
	// Bubble Tea has no shift+enter key constant; a KeyRunes message whose
	// String() is "shift+enter" exercises the same branch.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("shift+enter")})
	m = updated.(*tuiModel)
	if !m.pasted {
		t.Fatal("shift+enter must not clear the paste origin")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if !m.busy {
		t.Fatal("multiline paste should submit as a prompt")
	}
	if got := waitSubmitted(t, submitted); got != "!echo literal\n" {
		t.Fatalf("submitted %q, want literal newline payload", got)
	}
}

func TestTUIBrowserPromptUsesLiteralSource(t *testing.T) {
	m, submitted := submitCollector(t)
	const input = "  /compact\nkeep this whitespace  "
	updated, _ := m.Update(browserPromptMsg{text: input})
	nm := updated.(*tuiModel)
	if !nm.busy {
		t.Fatal("browser prompt should start a turn")
	}
	if got := waitSubmitted(t, submitted); got != input {
		t.Fatalf("submitted %q, want exact browser payload %q", got, input)
	}
}

func TestTUITypingDoesNotReflowUnchangedTranscriptViewport(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.lines = []string{"existing transcript"}
	m.applySize()
	const marker = "viewport content must remain untouched"
	m.vp.SetContent(marker)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(*tuiModel)
	if got := m.vp.View(); !strings.Contains(got, marker) {
		t.Fatalf("typing in the same composer row reflowed the transcript: %q", got)
	}

	// A real geometry change must still rebuild viewport content.
	m.width = 70
	m.applySize()
	if got := m.vp.View(); strings.Contains(got, marker) {
		t.Fatal("transcript geometry change did not reflow")
	}
}

// Compile-time guard: tests must keep using the real source type. Update this
// when InputSource gains values so the routing tests are revisited.
var _ = agent.InputFromKeyboard
