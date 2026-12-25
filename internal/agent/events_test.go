package agent

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/md"
)

func TestEventBusDeliversToSubscribers(t *testing.T) {
	b := core.NewBus()
	var mu sync.Mutex
	var got []Event
	unsub := b.Subscribe(SubscriberFunc(func(e Event) {
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	}))
	b.Emit(Event{Kind: EvToolCall, Tool: "read_file", Text: `{"path":"x"}`})
	b.Emit(Event{Kind: EvLine, Text: "hello"})
	if len(got) != 2 {
		t.Fatalf("expected 2 events, got %d", len(got))
	}
	if got[0].Kind != EvToolCall || got[0].Tool != "read_file" {
		t.Fatalf("first event wrong: %+v", got[0])
	}
	if got[0].Time.IsZero() {
		t.Fatal("emit must stamp Time")
	}
	// After unsubscribe, no more events land.
	unsub()
	b.Emit(Event{Kind: EvLine, Text: "after"})
	if len(got) != 2 {
		t.Fatalf("unsubscribe must stop delivery, got %d events", len(got))
	}
}

func TestEventBusMultipleSubscribers(t *testing.T) {
	b := core.NewBus()
	var a, c int
	b.Subscribe(SubscriberFunc(func(Event) { a++ }))
	b.Subscribe(SubscriberFunc(func(Event) { c++ }))
	b.Emit(Event{Kind: EvLine, Text: "x"})
	if a != 1 || c != 1 {
		t.Fatalf("both subscribers must receive: a=%d c=%d", a, c)
	}
}

func TestStdoutSubscriberSilent(t *testing.T) {
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = true
	t.Cleanup(func() { useColor = oldColor })

	s := &stdoutSubscriber{silent: true}
	s.OnEvent(Event{Kind: EvToolCall, Tool: "x", Text: "y"})
	s.OnEvent(Event{Kind: EvError, Text: "boom"})
	if buf.Len() != 0 {
		t.Fatalf("silenced subscriber wrote terminal output: %q", buf.String())
	}
}

func TestEmitHelpersUseGlobalBus(t *testing.T) {
	var got []Event
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) { got = append(got, e) }))
	defer unsub()
	emitToolCall("grep", "pattern")
	emitToolCallInline("read_file", "x")
	emitError("nope")
	if len(got) != 3 {
		t.Fatalf("expected 3 events via global emitters, got %d", len(got))
	}
	if got[1].Meta["inline"] != "1" {
		t.Fatalf("inline emitter must set the inline meta: %+v", got[1])
	}
}

// TestAssistantContentReachesBusNotStdout verifies the migration: assistant
// content is emitted to the bus (for the dashboard) but the stdout
// subscriber ignores it (mdWriter prints to the terminal directly), so the
// terminal never double-prints.
func TestStdoutSubscriberIgnoresContent(t *testing.T) {
	var buf bytes.Buffer
	restore := SetOutputSink(NewWriterOutputSink(&buf, true))
	t.Cleanup(restore)
	oldColor := useColor
	useColor = true
	t.Cleanup(func() { useColor = oldColor })

	s := &stdoutSubscriber{}
	s.OnEvent(Event{Kind: EvAssistant, Text: "hello"})
	s.OnEvent(Event{Kind: EvToken, Text: "tok"})
	s.OnEvent(Event{Kind: EvUser, Text: "my prompt"})
	if buf.Len() != 0 {
		t.Fatalf("stdout subscriber must leave assistant/user content to their owners: %q", buf.String())
	}
}

func TestMDWriterEmitsAssistantToBus(t *testing.T) {
	var got []string
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvAssistant {
			got = append(got, e.Text)
		}
	}))
	defer unsub()
	saved := useColor
	useColor = true
	defer func() { useColor = saved }()
	m := md.NewMDWriter()
	m.Write("first line\nsecond ")
	m.Write("line\n")
	m.Flush()
	if len(got) < 2 || got[0] != "first line" {
		t.Fatalf("assistant lines must reach the bus: %v", got)
	}
}

// TestMigratedHotPathEmitsColorHints verifies emitLineC carries the color
// through to subscribers (the dashboard/TUI use it; stdout renders via tint).
func TestEmitLineCColorHint(t *testing.T) {
	var got Event
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvLine {
			got = e
		}
	}))
	defer unsub()
	emitLineC(cYellow, "  ⏱ budget warning")
	if got.Color != cYellow {
		t.Fatalf("color hint lost: %q", got.Color)
	}
	if got.Text != "  ⏱ budget warning" {
		t.Fatalf("text wrong: %q", got.Text)
	}
}

func TestEmitStatsCarriesMeta(t *testing.T) {
	var got Event
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvStats {
			got = e
		}
	}))
	defer unsub()
	emitStats("req: ...", map[string]string{"gen": "42"})
	if got.Meta["gen"] != "42" {
		t.Fatalf("stats meta lost: %+v", got.Meta)
	}
}

func TestEmitBusyLifecycle(t *testing.T) {
	var vals []string
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvBusy {
			vals = append(vals, e.Text)
		}
	}))
	defer unsub()
	emitBusy(true)
	emitBusy(false)
	if len(vals) != 2 || vals[0] != "1" || vals[1] != "0" {
		t.Fatalf("busy events wrong: %v", vals)
	}
}

func TestRunTurnEmitsBusyEvents(t *testing.T) {
	// Busy belongs to the complete controller operation. Nested model calls
	// must not emit an idle event while the operation is still running.
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var seq []string
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvBusy {
			mu.Lock()
			seq = append(seq, e.Text)
			mu.Unlock()
		}
	}))
	defer unsub()

	oldColor, oldVerify := useColor, runtimeVerifyCommand()
	useColor = false
	setRuntimeVerifyCommand("")
	t.Cleanup(func() {
		useColor = oldColor
		setRuntimeVerifyCommand(oldVerify)
	})

	setTestHome(t, t.TempDir())
	st := newTestSessionStore(t, t.TempDir())
	ctrl := NewSessionController(srv.URL, "test-model", &Sandbox{Root: t.TempDir()}, st, []Message{{Role: "system", Content: "test"}})
	result := ctrl.RunPrompt("hi")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	mu.Lock()
	got := append([]string(nil), seq...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "1" || got[1] != "0" {
		t.Fatalf("busy lifecycle = %v, want [1 0]", got)
	}
	msgs := result.Messages
	if len(msgs) == 0 || msgs[len(msgs)-1].Content != "done" {
		t.Fatalf("turn did not complete through the real loop: %+v", msgs)
	}
}

// TestStdoutOverwriteTracksOpenState verifies the stdout subscriber's
// in-place-line bookkeeping: an overwrite opens the line (owActive), a
// second overwrite with the same key stays "open" (erase+reprint, not a new
// line), and a clear closes it. This only exercises the state machine, not
// actual terminal output (no TTY in tests).
func TestStdoutOverwriteTracksOpenState(t *testing.T) {
	s := &stdoutSubscriber{}
	saved := useColor
	useColor = true
	defer func() { useColor = saved }()

	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Text: "thinking…"})
	if !s.owActive {
		t.Fatal("an overwrite with text should mark the in-place line as open")
	}
	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Text: "thinking harder…"})
	if !s.owActive {
		t.Fatal("a repeat overwrite should keep the line open (erase+reprint)")
	}
	// Any other event first erases the open overwrite line.
	s.OnEvent(Event{Kind: EvStatus, Text: "unrelated status"})
	if s.owActive {
		t.Fatal("a non-overwrite event should close/erase the open overwrite line")
	}
	// Re-open, then clear.
	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Text: "again"})
	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Meta: map[string]string{"clear": "1"}})
	if s.owActive {
		t.Fatal("a clear event should close the open overwrite line")
	}
}

// TestStdoutOverwriteDegradesWithoutTTY verifies that when useColor is false
// (piped/redirected output, no cursor control available) the subscriber
// falls back to plain scrolling lines instead of silently dropping status,
// and never tracks owActive (there's no in-place line to track).
func TestStdoutOverwriteDegradesWithoutTTY(t *testing.T) {
	s := &stdoutSubscriber{}
	saved := useColor
	useColor = false
	defer func() { useColor = saved }()

	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Text: "thinking…"})
	if s.owActive {
		t.Fatal("without a TTY there's no in-place line; owActive must stay false")
	}
	s.OnEvent(Event{Kind: EvOverwrite, Key: "spinner", Meta: map[string]string{"clear": "1"}})
	if s.owActive {
		t.Fatal("owActive must stay false after a clear too")
	}
}

func TestEmitDiffMarksRaw(t *testing.T) {
	var got Event
	unsub := bus.Subscribe(SubscriberFunc(func(e Event) {
		if e.Kind == EvLine && e.Meta != nil && e.Meta["raw"] == "1" {
			got = e
		}
	}))
	defer unsub()
	emitDiff("@@ -1,2 +1,2 @@\n- old\n+ new")
	if got.Meta["raw"] != "1" {
		t.Fatal("emitDiff must mark the event raw so the TUI skips markdown/wrap")
	}
	if !strings.Contains(got.Text, "@@") {
		t.Fatalf("diff text not carried: %q", got.Text)
	}
}
