package agent

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

func withTerminalWidth(t *testing.T, width int) {
	t.Helper()
	old := terminalWidth
	terminalWidth = func() int { return width }
	t.Cleanup(func() { terminalWidth = old })
}

func assertViewport(t *testing.T, text string, width int) {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("line %d exceeds viewport %d (width %d): %q", i+1, width, got, line)
		}
	}
}

func TestDisplayLineWrapsLongCLIText(t *testing.T) {
	withTerminalWidth(t, 32)
	long := "  error: " + strings.Repeat("very-long-token ", 12)
	got := displayLine(long, layoutWidth(), false)
	assertViewport(t, got, 32)
	if len(strings.Split(got, "\n")) < 2 {
		t.Fatalf("long CLI line was not wrapped: %q", got)
	}
}

func TestDisplayLinePreservesMultilineStructure(t *testing.T) {
	withTerminalWidth(t, 24)
	got := displayLine("first line\nsecond line\n\nfourth", layoutWidth(), false)
	if got != "first line\nsecond line\n\nfourth" {
		t.Fatalf("logical lines changed: %q", got)
	}
}

func TestDisplayLineStripsHostileControls(t *testing.T) {
	got := displayLine("safe\x1b[2J\x1b]52;c;bad\x07text", 80, false)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x07") {
		t.Fatalf("unsafe terminal controls survived: %q", got)
	}
	if !strings.Contains(got, "safe") || !strings.Contains(got, "text") {
		t.Fatalf("printable text was lost: %q", got)
	}
}

func TestApprovalPanelFitsNarrowTerminal(t *testing.T) {
	for _, width := range []int{24, 36, 44} {
		t.Run(fmt.Sprintf("width_%d", width), func(t *testing.T) {
			withTerminalWidth(t, width)
			command := `git commit -m "a very long subject that must wrap cleanly in a narrow terminal"`
			dir := "/mnt/c/Users/sean.davitt/projects/utilities/computah"
			panel := formatCommandApproval("Shell command approval", command, dir, "always allow exact")
			assertViewport(t, panel, width)
			flat := strings.Join(strings.Fields(strings.ReplaceAll(panel, "│", "")), " ")
			for _, action := range []string{"[y] run once", "[a] always allow exact", "[n] deny (default)"} {
				if !strings.Contains(flat, action) {
					t.Fatalf("approval choice %q is missing or truncated: %q", action, panel)
				}
			}
		})
	}
}

func TestApprovalPanelFitsNetworkRequestAt36Columns(t *testing.T) {
	withTerminalWidth(t, 36)
	panel := formatSimpleApproval("Network request", "https://example.com/a/very/long/path/that/must/remain/readable", "")
	assertViewport(t, panel, 36)
	flat := strings.Join(strings.Fields(strings.ReplaceAll(panel, "│", "")), " ")
	for _, action := range []string{"[y] run once", "[n] deny (default)"} {
		if !strings.Contains(flat, action) {
			t.Fatalf("network approval choice %q is missing or truncated: %q", action, panel)
		}
	}
}

func TestApprovalQuestionFitsTerminalWidth(t *testing.T) {
	for _, width := range []int{20, 24, 36, 80} {
		t.Run(fmt.Sprintf("width_%d", width), func(t *testing.T) {
			withTerminalWidth(t, width)
			question := shortPrompt("Run command? [y=once / a=always / n=deny]")
			assertViewport(t, question, width)
			if !strings.HasPrefix(question, "Run command?") {
				t.Fatalf("question lost its action: %q", question)
			}
		})
	}
}

func TestToolCallFitsNarrowTerminal(t *testing.T) {
	withTerminalWidth(t, 36)
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = false
	t.Cleanup(func() { useColor = oldColor })

	s := &stdoutSubscriber{}
	s.OnEvent(Event{Kind: EvToolCall, Tool: "fetch_url", Text: "https://example.com/a/very/long/path/that/must/remain/readable"})
	assertViewport(t, strings.TrimSuffix(buf.String(), "\n"), 36)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("long tool call did not wrap: %q", buf.String())
	}
	if strings.TrimSpace(lines[0]) == "⚙" {
		t.Fatalf("tool glyph was orphaned on its own row: %q", buf.String())
	}

	buf.Reset()
	s.OnEvent(Event{Kind: EvToolCall, Tool: strings.Repeat("very-long-tool-name", 3), Text: "value"})
	assertViewport(t, strings.TrimSuffix(buf.String(), "\n"), 36)
	lines = strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "⚙" {
		t.Fatalf("long tool name orphaned the tool glyph: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "value") {
		t.Fatalf("long tool name lost arguments: %q", buf.String())
	}
}

func TestStdoutSubscriberWrapsReportsAndErrors(t *testing.T) {
	withTerminalWidth(t, 30)
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = false
	t.Cleanup(func() { useColor = oldColor })

	s := &stdoutSubscriber{}
	s.OnEvent(Event{Kind: EvError, Text: "error: " + strings.Repeat("failure detail ", 8)})
	assertViewport(t, strings.TrimSuffix(buf.String(), "\n"), 30)
	if !strings.Contains(buf.String(), "failure detail") {
		t.Fatalf("wrapped error lost content: %q", buf.String())
	}
}

func TestStdoutSubscriberPreservesMultilineStatus(t *testing.T) {
	withTerminalWidth(t, 80)
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = false
	t.Cleanup(func() { useColor = oldColor })

	s := &stdoutSubscriber{}
	s.OnEvent(Event{Kind: EvStatus, Text: "first\nsecond"})
	if !strings.Contains(buf.String(), "first\nsecond") {
		t.Fatalf("status lines were collapsed: %q", buf.String())
	}
}

func TestViewportWriterWrapsStreamingOutput(t *testing.T) {
	var buf bytes.Buffer
	oldSink := outputState.sink
	outputState.sink = &writerSink{out: &buf, terminal: true}
	t.Cleanup(func() { outputState.sink = oldSink })

	w := newViewportWriter(func() int { return 24 }, "  │ ")
	_, _ = io.WriteString(w, "a very long line that must wrap cleanly\nlast")
	w.Flush()
	got := strings.TrimSuffix(buf.String(), "\n")
	assertViewport(t, got, 24)
	if !strings.Contains(got, "last") {
		t.Fatalf("partial final line was lost: %q", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if !strings.HasPrefix(line, "  │ ") {
			t.Fatalf("command output lost its gutter: %q", line)
		}
	}
}

func TestCleanBlockPreservesSGRForDiffs(t *testing.T) {
	input := "\x1b[31mred\x1b[0m\x1b[2J\nnext"
	got := cleanBlock(input, true)
	if !strings.Contains(got, "\x1b[31mred\x1b[0m") {
		t.Fatalf("SGR styling was lost: %q", got)
	}
	if strings.Contains(got, "\x1b[2J") {
		t.Fatalf("cursor control survived: %q", got)
	}
	if !strings.Contains(got, "\nnext") {
		t.Fatalf("line break was lost: %q", got)
	}
}

func TestApprovalTerminalPanelAndDecision(t *testing.T) {
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = false
	t.Cleanup(func() { useColor = oldColor })

	unsub := bus.Subscribe(stdoutSub)
	t.Cleanup(unsub)

	oldLines := lines
	lines = make(chan string, 1)
	lines <- "a"
	t.Cleanup(func() { lines = oldLines })

	b := &approvalBrokerT{mode: approvalTerminal}
	d := b.requestTerminalPanel(formatSimpleApproval("Network request", "https://example.com", ""), "Approve? [y=once / n=deny]")
	if d != approveAlways {
		t.Fatalf("decision = %v, want approveAlways", d)
	}
	if !strings.Contains(buf.String(), "Network request") {
		t.Fatalf("terminal approval panel was not rendered: %q", buf.String())
	}
}

func TestApprovalDoesNotPassLongPanelAsInputPrompt(t *testing.T) {
	oldLines := lines
	lines = make(chan string, 1)
	lines <- "n"
	t.Cleanup(func() { lines = oldLines })

	b := &approvalBrokerT{mode: approvalTerminal}
	longURL := "https://example.com/" + strings.Repeat("a", 300)
	if d := b.request(longURL, "fetch"); d != approveDeny {
		t.Fatalf("decision = %v, want deny", d)
	}
}

// TestPTYApprovalPanelFitsViewport drives the real raw-mode terminal path in
// a pseudo-terminal sized to a narrow viewport. It proves the actual CLI
// output, not only the formatter, stays inside the user's terminal.
func TestPTYApprovalPanelFitsViewport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pseudo-terminals are not supported on Windows")
	}
	ptmx, tts, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptmx.Close()
	defer tts.Close()
	if err := pty.Setsize(tts, &pty.Winsize{Rows: 24, Cols: 36}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLUMNS", "36")

	oldIn, oldOut, oldForce, oldTerm, oldWatch := ttyIn, ttyOut, forceTTY, uiTerm, uiWatch
	oldWidth := terminalWidth
	ttyIn, ttyOut, forceTTY, uiTerm, uiWatch = tts, tts, true, nil, nil
	terminalWidth = func() int { return 36 }
	t.Cleanup(func() {
		ttyIn, ttyOut, forceTTY, uiTerm, uiWatch = oldIn, oldOut, oldForce, oldTerm, oldWatch
		terminalWidth = oldWidth
	})
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := ptmx.Read(buf); err != nil {
				return
			}
		}
	}()

	var out bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&out, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = false
	t.Cleanup(func() { useColor = oldColor })
	unsub := bus.Subscribe(stdoutSub)
	t.Cleanup(unsub)

	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = ptmx.WriteString("n\r")
	}()
	panel := formatCommandApproval("Shell command approval", strings.Repeat("long-command-token ", 10), "/tmp/project", "always allow the exact command")
	b := &approvalBrokerT{mode: approvalTerminal}
	if d := b.requestTerminalPanel(panel, "Run command? [y=once / a=always / n=deny]"); d != approveDeny {
		t.Fatalf("decision = %v, want deny", d)
	}
	assertViewport(t, strings.TrimSuffix(out.String(), "\n"), 36)
	if !strings.Contains(out.String(), "Shell command approval") {
		t.Fatalf("approval heading missing from PTY transcript: %q", out.String())
	}
}
