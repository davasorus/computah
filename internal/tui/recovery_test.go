package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTUIRestoredTranscriptRendersUserAndAssistant(t *testing.T) {
	messages := []core.Message{
		{Role: "system", Content: "system prompt"},
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "tool", Content: "tool output must not become transcript"},
		{Role: "user", Content: "follow up"},
	}
	m := newTUIModel(func(string) {}, messages, nil)
	joined := strings.Join(m.lines, "\n")
	for _, want := range []string{"first question", "first answer", "follow up"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("restored transcript missing %q: %q", want, joined)
		}
	}
	if strings.Contains(joined, "system prompt") || strings.Contains(joined, "tool output must not become transcript") {
		t.Fatalf("restored transcript leaked model/tool context: %q", joined)
	}
}

func TestTUITurnErrorSurfacesAndBareEnterRetries(t *testing.T) {
	oldSender := turnSender
	t.Cleanup(func() { turnSender = oldSender })
	sent := make(chan tea.Msg, 2)
	turnSender = func(msg tea.Msg) { sent <- msg }
	// First model request fails; the retry succeeds.
	agent.StartRuntime()
	t.Cleanup(agent.CancelRuntime)
	var streamed strings.Builder
	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(e core.Event) {
		if e.Kind == core.EvAssistant {
			streamed.WriteString(e.Text)
		}
	}))
	t.Cleanup(unsub)
	var requestCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestCount.Add(1) == 1 {
			http.Error(w, `{"error":{"message":"temporary outage"}}`, http.StatusBadRequest)
			return
		}
		writeSSEReply(w, "recovered")
	}))
	t.Cleanup(srv.Close)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	owner := newTUIOwner(srv.URL, "test-model", &agent.Sandbox{Root: t.TempDir()}, st, nil)
	m := newTUIModel(func(string) {}, nil, nil)
	m.owner = owner
	m.width, m.height = 100, 30
	m.applySize()

	// A failed owner turn must report completion so the TUI clears busy and
	// renders the error instead of appearing frozen.
	m.startPromptFrom("recover me", agent.InputFromKeyboard)
	var msg tea.Msg
	select {
	case msg = <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("owner turn did not report completion")
	}
	updated, _ := m.Update(msg)
	nm := updated.(*tuiModel)
	if nm.busy {
		t.Fatal("turn completion must clear busy state")
	}
	joined := strings.Join(nm.lines, "\n")
	if !strings.Contains(joined, "error:") {
		t.Fatalf("failed turn should surface an error: %q", joined)
	}
	if !strings.Contains(joined, "press Enter to retry") {
		t.Fatalf("failed turn should show retry affordance: %q", joined)
	}

	// Bare Enter uses the controller's saved failed prompt and reports a
	// second completion through the same path.
	updated, _ = nm.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm = updated.(*tuiModel)
	if !nm.busy {
		t.Fatal("bare Enter should begin retry")
	}
	select {
	case msg = <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not report completion")
	}
	updated, _ = nm.Update(msg)
	nm = updated.(*tuiModel)
	if nm.busy {
		t.Fatal("retry completion must clear busy state")
	}
	if nm.owner.canRetry() {
		t.Fatal("successful retry must clear retry state")
	}
	if got := streamed.String(); !strings.Contains(got, "recovered") {
		t.Fatalf("retry did not stream recovered response: %q", got)
	}
}

func writeSSEReply(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	content := fmt.Sprintf("%q", text)
	_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", content)
	_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
