package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// transcriptViewport is the scroll surface for the conversation. The bubbles
// viewport rebuilds and measures every line on each SetContent call, which
// makes streaming cost grow with the full transcript. This type keeps the
// same dimensions and scrolling semantics, but accepts line-range updates.
//
// The transcript is already wrapped to Width before it reaches this type.
// Horizontal scrolling is intentionally omitted because the TUI never exposed
// it: regular lines are pre-wrapped and pre-formatted blocks are verbatim.
type transcriptViewport struct {
	Width   int
	Height  int
	YOffset int

	lines []string
}

func newTranscriptViewport(width, height int) transcriptViewport {
	return transcriptViewport{Width: width, Height: height}
}

func splitViewportLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func (v *transcriptViewport) SetContent(s string) {
	v.lines = splitViewportLines(s)
	v.clampOffset()
}

func (v *transcriptViewport) SetLines(lines []string) {
	v.lines = append(v.lines[:0], lines...)
	v.clampOffset()
}

func (v *transcriptViewport) AppendLines(lines []string) {
	if len(lines) == 0 {
		return
	}
	v.lines = append(v.lines, lines...)
	v.clampOffset()
}

// ReplaceRange replaces count rendered lines at start with lines. It is used
// for an in-place transcript update, such as an overwrite line.
func (v *transcriptViewport) ReplaceRange(start, count int, lines []string) {
	if start < 0 || start > len(v.lines) || count < 0 || start+count > len(v.lines) {
		return
	}
	oldLen := len(v.lines)
	v.lines = append(v.lines, make([]string, len(lines))...)
	copy(v.lines[start+len(lines):], v.lines[start+count:oldLen])
	copy(v.lines[start:], lines)
	v.lines = v.lines[:oldLen-count+len(lines)]
	v.clampOffset()
}

func (v *transcriptViewport) LineCount() int { return len(v.lines) }

func (v *transcriptViewport) maxYOffset() int {
	return max(0, len(v.lines)-v.Height)
}

func (v *transcriptViewport) clampOffset() {
	v.YOffset = max(0, min(v.YOffset, v.maxYOffset()))
}

func (v *transcriptViewport) AtTop() bool { return v.YOffset <= 0 }

func (v *transcriptViewport) AtBottom() bool { return v.YOffset >= v.maxYOffset() }

func (v *transcriptViewport) SetYOffset(n int) {
	v.YOffset = max(0, min(n, v.maxYOffset()))
}

func (v *transcriptViewport) GotoTop() []string {
	v.YOffset = 0
	return v.visibleLines()
}

func (v *transcriptViewport) GotoBottom() []string {
	v.YOffset = v.maxYOffset()
	return v.visibleLines()
}

func (v *transcriptViewport) ScrollUp(n int) []string {
	v.SetYOffset(v.YOffset - n)
	return v.visibleLines()
}

func (v *transcriptViewport) ScrollDown(n int) []string {
	v.SetYOffset(v.YOffset + n)
	return v.visibleLines()
}

func (v *transcriptViewport) PageUp() []string {
	return v.ScrollUp(v.Height)
}

func (v *transcriptViewport) PageDown() []string {
	return v.ScrollDown(v.Height)
}

func (v *transcriptViewport) HalfPageUp() []string {
	return v.ScrollUp(max(1, v.Height/2))
}

func (v *transcriptViewport) HalfPageDown() []string {
	return v.ScrollDown(max(1, v.Height/2))
}

func (v *transcriptViewport) VisibleLineCount() int {
	return len(v.visibleLines())
}

func (v *transcriptViewport) visibleLines() []string {
	if len(v.lines) == 0 || v.Height <= 0 {
		return nil
	}
	top := max(0, min(v.YOffset, v.maxYOffset()))
	bottom := min(len(v.lines), top+v.Height)
	return v.lines[top:bottom]
}

// Update handles the paging and wheel messages forwarded by the TUI. Typing
// keys never reach the transcript, so history and text editing stay in the
// composer.
func (v transcriptViewport) Update(msg tea.Msg) (transcriptViewport, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "pgup":
			v.PageUp()
		case "pgdown":
			v.PageDown()
		case "home":
			v.GotoTop()
		case "end":
			v.GotoBottom()
		case "up":
			v.ScrollUp(1)
		case "down":
			v.ScrollDown(1)
		}
	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			v.ScrollUp(3)
		case tea.MouseButtonWheelDown:
			v.ScrollDown(3)
		}
	}
	return v, nil
}

func (v transcriptViewport) View() string {
	if v.Height < 1 || v.Width < 1 {
		return ""
	}
	visible := v.visibleLines()
	content := lipgloss.NewStyle().
		Width(v.Width).
		Height(v.Height).
		MaxHeight(v.Height).
		MaxWidth(v.Width).
		Render(strings.Join(visible, "\n"))
	return content
}
