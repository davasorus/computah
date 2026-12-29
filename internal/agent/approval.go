// Approval broker — routes tool-approval prompts to whatever interface can
// actually answer them.
//
// Mutating commands and tools prompt for approval ([y/N/a]). Historically
// that prompt was a terminal read (askLine), which works for the REPL but
// hangs headless (no terminal) and can't reach the web UI. The broker
// abstracts "ask the user to approve X" so it can be answered from the
// terminal OR the browser, depending on which front-end is driving.
//
//   - Terminal mode (default, plain REPL): prompts via askLine as before.
//   - Web mode (headless, or -serve-write when chosen): emits an EvApproval
//     event the dashboard renders as Approve/Deny/Always buttons, and blocks
//     on a response delivered via POST /api/approve.
package agent

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// approvalDecision is the normalized answer regardless of source.
type approvalDecision int

const (
	approveOnce   approvalDecision = iota // run this once
	approveAlways                         // run and add to allowlist
	approveDeny                           // refuse
)

// approvalMode selects how approvals are gathered.
type approvalModeT int

const (
	approvalTerminal approvalModeT = iota // askLine on the terminal
	approvalWeb                           // route to the dashboard
	approvalTUI                           // route to the Bubble Tea owner
)

type approvalBrokerT struct {
	mu   sync.Mutex
	mode approvalModeT
	// tuiHandler is installed by the TUI. It must deliver the request through
	// Bubble Tea and return the user's decision.
	tuiHandler func(id, prompt, tool string, allowAlways bool) approvalDecision
	// pending is the in-flight web approval (only one at a time — tool
	// execution is serial per turn). Answer is delivered on the channel.
	pending *pendingApproval
}

type pendingApproval struct {
	id          string
	prompt      string
	tool        string
	allowAlways bool
	respCh      chan approvalDecision
}

// ApprovalAnswer is the result of delivering a frontend approval decision.
type ApprovalAnswer int

const (
	ApprovalAccepted ApprovalAnswer = iota
	ApprovalNotFound
	ApprovalAlwaysForbidden
)

var approvals = &approvalBrokerT{}

// setApprovalMode is called at startup once the front-end is known.
// setMode is called at startup once the front-end is known.
func (b *approvalBrokerT) setMode(m approvalModeT) {
	b.mu.Lock()
	b.mode = m
	b.mu.Unlock()
}

func SetApprovalMode(m approvalModeT) {
	approvals.mu.Lock()
	approvals.mode = m
	approvals.mu.Unlock()
}

// request asks the user to approve an action. tok is the command/tool token
// used for the "always allow" label. Returns the decision.
func (b *approvalBrokerT) modeForRequest() approvalModeT {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mode
}

// request asks the user to approve an action. tok is the command/tool token
// used for the "always allow" label. Returns the decision.
func (b *approvalBrokerT) request(prompt, tok string) approvalDecision {
	return b.requestWithAlways(prompt, tok, true)
}

// requestWithoutAlways asks for a one-time decision. It is used for actions
// that have no durable allow-rule representation, such as MCP tools and
// command tools. Frontends must not show an "always" choice for these.
func (b *approvalBrokerT) requestWithoutAlways(prompt, tok string) approvalDecision {
	return b.requestWithAlways(prompt, tok, false)
}

func (b *approvalBrokerT) requestWithAlways(prompt, tok string, allowAlways bool) approvalDecision {
	b.mu.Lock()
	mode := b.mode
	b.mu.Unlock()

	switch mode {
	case approvalTerminal:
		return b.requestTerminal(prompt, tok, allowAlways)
	case approvalTUI:
		b.mu.Lock()
		h := b.tuiHandler
		b.mu.Unlock()
		if h == nil {
			return approveDeny
		}
		id := fmt.Sprintf("apr-%d", time.Now().UnixNano())
		return h(id, prompt, tok, allowAlways)
	default:
		return b.requestWeb(prompt, tok, allowAlways)
	}
}

// requestCommand is the shell-command approval path. The terminal gets a
// structured panel; alternate frontends receive the command as the prompt.
func (b *approvalBrokerT) requestCommand(command, dir string) approvalDecision {
	tok := strings.Fields(command)[0]
	b.mu.Lock()
	mode := b.mode
	b.mu.Unlock()
	if mode != approvalTerminal {
		return b.request(command, tok)
	}
	panel := formatCommandApproval("Shell command approval", command, dir, "always allow the exact command")
	return b.requestTerminalPanel(panel, "Run? [y/a/n]")
}

// setTUIApprovalHandler installs the Bubble Tea bridge and switches approval
// mode. A nil handler restores terminal approval.
func setTUIApprovalHandler(h func(id, prompt, tool string, allowAlways bool) approvalDecision) {
	approvals.mu.Lock()
	if h == nil {
		approvals.mode = approvalTerminal
		approvals.tuiHandler = nil
	} else {
		approvals.mode = approvalTUI
		approvals.tuiHandler = h
	}
	approvals.mu.Unlock()
}

func (b *approvalBrokerT) requestTerminal(prompt, tok string, allowAlways bool) approvalDecision {
	title := "Action approval"
	always := "always allow the exact command"
	if !allowAlways {
		always = ""
	}
	switch {
	case tok == "fetch":
		title = "Network request"
		always = ""
	case strings.HasPrefix(prompt, "run command tool "):
		title = "Command tool approval"
		always = ""
	case strings.HasPrefix(prompt, "call MCP tool "):
		title = "MCP tool approval"
		always = ""
	}
	panel := formatSimpleApproval(title, prompt, always)
	question := "Approve? [y=once"
	if always != "" {
		question += " / a=always"
	}
	question += " / n=deny]"
	return b.requestTerminalPanel(panel, question)
}

func (b *approvalBrokerT) requestTerminalPanel(panel, question string) approvalDecision {
	emitLineC(cCyan, panel)
	answerLine, ok := askLine(shortPrompt(question))
	if !ok {
		return approveDeny
	}
	switch normalizeApproval(answerLine) {
	case "y":
		return approveOnce
	case "a":
		return approveAlways
	default:
		return approveDeny
	}
}

func (b *approvalBrokerT) requestWeb(prompt, tok string, allowAlways bool) approvalDecision {
	p := &pendingApproval{
		id:          fmt.Sprintf("apr-%d", time.Now().UnixNano()),
		prompt:      prompt,
		tool:        tok,
		allowAlways: allowAlways,
		respCh:      make(chan approvalDecision, 1),
	}
	b.mu.Lock()
	b.pending = p
	b.mu.Unlock()

	// Tell the dashboard to show approve/deny buttons. The metadata makes
	// the "always" capability explicit so the browser can hide a choice that
	// would otherwise do nothing.
	bus.Emit(Event{Kind: EvApproval, Text: prompt, Tool: tok, Meta: map[string]string{
		"id":           p.id,
		"allow_always": fmt.Sprintf("%t", allowAlways),
	}})
	core.EmitState(CurrentDashboardState())

	// Block until the browser answers (or a long timeout as a safety net so
	// a closed browser can't wedge the agent forever).
	timer := time.NewTimer(10 * time.Minute)
	defer timer.Stop()
	select {
	case d := <-p.respCh:
		b.clearPending(p.id)
		return d
	case <-RuntimeDone():
		b.clearPending(p.id)
		return approveDeny
	case <-timer.C:
		b.clearPending(p.id)
		emitError("  approval timed out after 10 min with no response — denying")
		return approveDeny
	}
}

func (b *approvalBrokerT) clearPending(id string) {
	b.mu.Lock()
	if b.pending != nil && b.pending.id == id {
		b.pending = nil
	}
	b.mu.Unlock()
	core.EmitState(CurrentDashboardState())
}

// pendingSnapshot returns the current web approval request, if any. The
// dashboard uses it to restore a pending approval after an SSE reconnect
// instead of leaving the turn blocked (WEB-3).
func (b *approvalBrokerT) pendingSnapshot() (WebApproval, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		return WebApproval{}, false
	}
	return WebApproval{
		ID:          b.pending.id,
		Prompt:      b.pending.prompt,
		Tool:        b.pending.tool,
		AllowAlways: b.pending.allowAlways,
	}, true
}

// ApprovalNotFound when no matching pending approval exists (stale/duplicate
// click), and ApprovalAlwaysForbidden when the action cannot store a durable
// rule. Claiming the pending request under the lock ensures only one racing
// answer wins.
func (b *approvalBrokerT) answerWeb(id string, d approvalDecision) ApprovalAnswer {
	b.mu.Lock()
	p := b.pending
	if p == nil || p.id != id {
		b.mu.Unlock()
		return ApprovalNotFound
	}
	if d == approveAlways && !p.allowAlways {
		b.mu.Unlock()
		return ApprovalAlwaysForbidden
	}
	b.pending = nil
	b.mu.Unlock()

	select {
	case p.respCh <- d:
		return ApprovalAccepted
	default:
		return ApprovalNotFound
	}
}

// normalizeApproval maps a raw text answer to y/a/n.
func normalizeApproval(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "y", "yes":
		return "y"
	case "a", "always":
		return "a"
	default:
		return "n"
	}
}
