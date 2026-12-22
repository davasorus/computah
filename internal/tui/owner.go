package tui

import (
	"os"
	"strconv"
	"sync"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// tuiOwner serializes every operation that reads or changes canonical
// messages. Frontends send commands to this owner; only the owner mutates
// messages and persists the session.
type tuiOwner struct {
	opMu       sync.Mutex
	shutdownMu sync.Mutex
	stopped    bool

	mu       sync.RWMutex
	messages []core.Message
	st       *agent.SessionStore
	sb       *agent.Sandbox
	baseURL  string
	model    string
}

func newTUIOwner(baseURL, model string, sb *agent.Sandbox, st *agent.SessionStore, messages []core.Message) *tuiOwner {
	return &tuiOwner{
		messages: append([]core.Message(nil), messages...),
		st:       st,
		sb:       sb,
		baseURL:  baseURL,
		model:    model,
	}
}

func (o *tuiOwner) snapshot() []core.Message {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make([]core.Message, len(o.messages))
	copy(out, o.messages)
	return out
}

func (o *tuiOwner) replace(messages []core.Message) {
	o.mu.Lock()
	o.messages = append([]core.Message(nil), messages...)
	o.mu.Unlock()
}

func (o *tuiOwner) append(message core.Message) {
	o.mu.Lock()
	o.messages = append(o.messages, message)
	o.mu.Unlock()
}

func (o *tuiOwner) persist() {
	if o.st == nil {
		return
	}
	o.st.Append(o.snapshot())
}

func (o *tuiOwner) runPrompt(text string) {
	o.opMu.Lock()
	defer o.opMu.Unlock()

	o.append(core.Message{Role: "user", Content: text})
	messages := agent.RunTurn(o.baseURL, o.model, o.sb, o.st, o.snapshot())
	o.replace(messages)
	o.persist()
}

func (o *tuiOwner) runShell(command string) {
	o.opMu.Lock()
	defer o.opMu.Unlock()

	out, code, err := agent.ExecShell(command, o.sb.Root, true)
	if agent.RuntimeStopped() {
		return
	}
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	core.EmitLine(agent.Tail(out, 4096))
	o.append(core.Message{
		Role:    "user",
		Content: "[shell] $ " + command + " (exit " + strconv.Itoa(code) + detail + ")\n" + agent.Tail(out, 8192),
	})
	o.persist()
}

func (o *tuiOwner) attachFile(path string) {
	o.opMu.Lock()
	defer o.opMu.Unlock()

	abs, err := core.ConfinePath(o.sb.Root, path)
	if err != nil {
		core.EmitError("  @ " + err.Error())
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		core.EmitError("  @ cannot read " + path + ": " + err.Error())
		return
	}
	o.append(core.Message{
		Role:    "user",
		Content: "[attached " + path + "]\n" + string(data),
	})
	o.persist()
	core.EmitLine("  @ attached " + path + " (" + strconv.Itoa(len(data)) + " bytes)")
}

func (o *tuiOwner) runInfoCommand(command string) {
	o.opMu.Lock()
	defer o.opMu.Unlock()

	if out, handled := agent.RunInfoCommand(command, o.baseURL, o.model, o.snapshot(), o.st); handled {
		core.EmitLine(out)
		return
	}
	core.EmitStatus("  " + command + " — stateful commands (/plan, /commit, /reload, …) run in the REPL for now")
}

// shutdown waits for an in-flight operation to observe cancellation, then
// persists the final canonical message list on the owner path. It is safe to
// call from UI and deferred cleanup paths.
func (o *tuiOwner) shutdown() {
	agent.CancelRuntime()
	o.shutdownMu.Lock()
	defer o.shutdownMu.Unlock()
	if o.stopped {
		return
	}
	o.stopped = true
	o.opMu.Lock()
	defer o.opMu.Unlock()
	o.persist()
}
