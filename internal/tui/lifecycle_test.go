package tui

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTUIApprovalDecisionFlow(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	resp := make(chan agent.ApprovalDecision, 1)
	updated, _ := m.Update(approvalRequestMsg{id: "a1", prompt: "run it?", tool: "run_command", allowAlways: false, resp: resp})
	nm := updated.(*tuiModel)
	updated, _ = nm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	nm = updated.(*tuiModel)
	if nm.approval == nil {
		t.Fatal("an unavailable always choice must not resolve the approval")
	}
	select {
	case d := <-resp:
		t.Fatalf("unavailable always choice produced decision %v", d)
	default:
	}
	if nm.approval == nil || nm.thinking != "approval required" {
		t.Fatalf("approval request was not shown: %+v", nm.approval)
	}
	updated, _ = nm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	nm = updated.(*tuiModel)
	select {
	case d := <-resp:
		if d != agent.ApproveOnce {
			t.Fatalf("decision = %v, want approve once", d)
		}
	case <-time.After(time.Second):
		t.Fatal("approval response not delivered")
	}
	if nm.approval != nil {
		t.Fatal("approval should clear after answer")
	}
}

func TestTUIApprovalCancelDeniesAndInterrupts(t *testing.T) {
	agent.StartRuntime()
	defer agent.CancelRuntime()
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	resp := make(chan agent.ApprovalDecision, 1)
	updated, _ := m.Update(approvalRequestMsg{id: "a2", prompt: "run it?", tool: "run_command", resp: resp})
	nm := updated.(*tuiModel)
	updated, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	nm = updated.(*tuiModel)
	select {
	case d := <-resp:
		if d != agent.ApproveDeny {
			t.Fatalf("cancellation decision = %v, want deny", d)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not answer approval")
	}
	if nm.stopping || agent.RuntimeStopped() {
		t.Fatal("first ctrl+c during approval must interrupt the turn, not stop the session")
	}
	if nm.lastInterrupt.IsZero() {
		t.Fatal("ctrl+c during approval must start the exit window")
	}
}

func TestTUIOperationsAreSerializedAndPersisted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	root := t.TempDir()
	owner := newTUIOwner("", "", &agent.Sandbox{Root: root}, st, nil)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				owner.append(core.Message{Role: "user", Content: "msg-" + strconv.Itoa(i)})
				owner.persist()
			case 1:
				owner.attachFile("missing-file")
			case 2:
				_ = owner.snapshot()
			}
		}(i)
	}
	wg.Wait()
	owner.shutdown()
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i += 3 {
		want := "msg-" + strconv.Itoa(i)
		if !strings.Contains(string(data), want) {
			t.Fatalf("persisted transcript missing %q", want)
		}
	}
}

func TestTUIRejectsNewPromptWhileStopping(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.stopping = true
	m.input.SetValue("do not start")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm := updated.(*tuiModel)
	if nm.busy {
		t.Fatal("stopping TUI must not start a new turn")
	}
}

func TestTUIOperationsMarkBusyBeforeStarting(t *testing.T) {
	tests := []struct {
		name  string
		input string
		label string
	}{
		{name: "shell", input: "!pwd", label: "running shell…"},
		{name: "file", input: "@README.md", label: "attaching file…"},
		{name: "command", input: "/stats", label: "running command…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTUIModel(func(string) {}, nil, nil)
			m.width, m.height = 100, 30
			m.onShell = func(string) {}
			m.onFile = func(string) {}
			m.onCommand = func(string) {}
			m.input.SetValue(tt.input)
			updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			nm := updated.(*tuiModel)
			if !nm.busy {
				t.Fatalf("%s must mark the TUI busy", tt.name)
			}
			if nm.thinking != tt.label {
				t.Fatalf("thinking = %q, want %q", nm.thinking, tt.label)
			}
		})
	}
}

func TestTUIOperationsDoNotStartWhileBusy(t *testing.T) {
	m := newTUIModel(func(string) {}, nil, nil)
	m.width, m.height = 100, 30
	m.busy = true
	started := make(chan struct{}, 3)
	m.onShell = func(string) { started <- struct{}{} }
	m.onFile = func(string) { started <- struct{}{} }
	m.onCommand = func(string) { started <- struct{}{} }
	for _, input := range []string{"!pwd", "@README.md", "/stats"} {
		m.input.SetValue(input)
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	}
	select {
	case <-started:
		t.Fatal("an operation started while the TUI was busy")
	default:
	}
}

func TestTUIShutdownIsIdempotentAndSerialized(t *testing.T) {
	agent.StartRuntime()
	defer agent.CancelRuntime()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	st := agent.NewSessionStore(t.TempDir())
	t.Cleanup(st.Close)
	owner := newTUIOwner("", "", &agent.Sandbox{Root: t.TempDir()}, st, nil)
	owner.append(core.Message{Role: "user", Content: "persist once"})

	const callers = 8
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner.shutdown()
		}()
	}
	wg.Wait()
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), `"content":"persist once"`); got != 1 {
		t.Fatalf("shutdown persisted the message %d times:\n%s", got, data)
	}
}
