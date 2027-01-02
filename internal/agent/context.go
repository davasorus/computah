// Context construction v2 — relevance over recency. On by default; false
// in config or /ctx v1 selects the full-transcript path.
//
// v1 sends the whole transcript, append-only, and trims with
// pruning/shrinking/compaction. Its virtue is KV-cache prefix reuse: within
// and across turns the server reprocesses only new suffixes (~25s measured
// for a cold 13k prompt, near-zero warm). Its vice is accumulation: a long
// session drags every stale tool output behind it forever.
//
// v2 REBUILDS the wire context at each turn boundary from what matters now:
//
//	[system prompt]
//	[post-compact summary, if present]
//	[the session's original goal, if it scrolled out of the window]
//	[recent dialogue: user messages + final assistant replies only]
//	[session state: modified files, checklist, elision note]
//	[the new user instruction]
//	[trailing harness instruction, if present]
//
// Session state changes whenever a file changes. Keep it in the volatile
// suffix, after stable dialogue, so those changes do not invalidate the
// KV-cache prefix for earlier conversation.
//
// Old tool outputs are deliberately absent — the model re-reads what it
// needs, and reads are cheap. The trade is a full prompt reprocess once per
// turn (bounded, small prompt) versus v1's growing-but-cached prompt. Which
// wins depends on session length and hardware; that's why this is a live
// toggle (/ctx v2, /ctx v1) and the per-turn cost prints dim — measure,
// then decide.
//
// INVARIANTS the distiller guarantees: never emits tool-role messages or
// assistant messages carrying tool_calls (so the wire can't contain orphaned
// halves of a call/result pair), always includes the newest user message,
// and never touches the canonical transcript — sessions persist full
// fidelity regardless of mode. One honest cost: mid-turn crash persistence
// is weaker in v2 (the turn's messages land in the session file at turn end,
// not per-iteration).
package agent

import "strings"

// contextV2 toggles distilled wire context (config "context_v2", /ctx).
// It defaults on; an explicit config false or /ctx v1 selects full context.
var contextV2 bool

// distillBudget caps the recent-dialogue window's estimated tokens
// (config "context_v2_budget").
var distillBudget = 6000

// contextV2Window caps the number of recent-dialogue messages kept
// (config "context_v2_window").
var contextV2Window = 12

// compactCarryOver returns the latest post-compact summary. It is harness
// context, not user dialogue, but must survive distillation or /compact would
// silently discard the only summary of the earlier session.
func compactCarryOver(messages []Message) (Message, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Origin == OriginHarness && strings.HasPrefix(m.Content, promptCompactCarryPrefix) {
			return m, true
		}
	}
	return Message{}, false
}

// dialogueMessages selects real user dialogue and final assistant replies.
// Harness-origin messages are synthetic (progress checks, verify feedback,
// interrupt markers, shell echoes) and must not become a session goal or
// inflate the dialogue window. Legacy messages without an Origin keep the
// historical bracket heuristic so existing transcripts still distill safely.
func dialogueMessages(messages []Message) []Message {
	var dialogue []Message
	for _, m := range messages {
		switch {
		case m.Role == "user":
			switch m.Origin {
			case OriginHarness:
				continue
			case OriginUser:
				dialogue = append(dialogue, m)
			default:
				if !strings.HasPrefix(m.Content, "[") {
					dialogue = append(dialogue, m)
				}
			}
		case m.Role == "assistant" && len(m.ToolCalls) == 0 && strings.TrimSpace(m.Content) != "":
			dialogue = append(dialogue, m)
		}
	}
	return dialogue
}

// trailingHarnessMessages returns the synthetic control instructions at the
// end of the canonical transcript. A verify failure or approved plan is the
// current instruction even though it is harness-authored; it must be the last
// wire message so the model acts on it. Historical harness messages remain
// excluded by dialogueMessages.
func trailingHarnessMessages(messages []Message) []Message {
	i := len(messages)
	for i > 0 {
		m := messages[i-1]
		if m.Role != "user" || m.Origin != OriginHarness {
			break
		}
		i--
	}
	return messages[i:]
}

// distill builds the v2 wire context from the canonical transcript.
// messages[0] must be the system prompt; the last message must be the new
// user instruction.
func distill(messages []Message, sb *Sandbox) []Message {
	return distillForSession(messages, sb, compatSession)
}

// nextUserAtOrAfter returns the first user-message index at or after start.
// It keeps trimming on user/reply boundaries even when a transcript contains
// consecutive assistant messages.
func nextUserAtOrAfter(dialogue []Message, start int) int {
	if start < 0 {
		start = 0
	}
	for i := start; i < len(dialogue); i++ {
		if dialogue[i].Role == "user" {
			return i
		}
	}
	return -1
}

// trimDialogueWindow applies count and token limits at stable exchange
// boundaries. The old implementation removed one message per excess, which
// moved the prefix on every turn. This implementation quantizes both limits
// to the same block boundaries, so the start moves only when a complete block
// crosses a limit.
// The newest message always remains, even if it alone exceeds the budget.
func trimDialogueWindow(dialogue []Message) []Message {
	if len(dialogue) == 0 {
		return dialogue
	}
	block := contextV2Window / 2
	if block < 2 {
		block = 2
	}

	// Quantized index candidates preserve the KV-cache prefix as new
	// dialogue arrives. A token-budget trim and a count trim agree on the
	// same candidates instead of moving to a different boundary on each turn.
	var start int
	for start = 0; start < len(dialogue)-1; start += block {
		boundary := nextUserAtOrAfter(dialogue, start)
		if boundary < 0 {
			break
		}
		remaining := len(dialogue) - boundary
		if remaining <= contextV2Window && estimateTokens(dialogue[boundary:]) <= distillBudget {
			start = boundary
			break
		}
	}
	if start >= len(dialogue) {
		start = len(dialogue) - 1
	}
	if boundary := nextUserAtOrAfter(dialogue, start); boundary >= 0 {
		start = boundary
	}
	return dialogue[start:]
}

// distillForSession builds the wire context with state from the active
// session. The compatibility wrapper keeps legacy tests and callers on the
// historical global checklist.
func distillForSession(messages []Message, sb *Sandbox, session *Session) []Message {
	if len(messages) < 2 {
		return messages
	}
	wire := []Message{messages[0]}

	body := messages[1:]
	trail := trailingHarnessMessages(body)
	body = body[:len(body)-len(trail)]
	if summary, ok := compactCarryOver(body); ok {
		wire = append(wire, summary)
	}

	// Keep the latest real instruction and its trailing assistant replies in
	// the volatile suffix. The suffix follows the state block, so verify
	// feedback can still be the final wire instruction.
	dialogue := dialogueMessages(body)
	var live []Message
	lastUser := -1
	for i := len(dialogue) - 1; i >= 0; i-- {
		if dialogue[i].Role == "user" {
			lastUser = i
			break
		}
	}
	if lastUser >= 0 {
		live = append(live, dialogue[lastUser:]...)
		dialogue = dialogue[:lastUser]
	}
	live = append(live, trail...)

	if len(live) == 0 {
		// Degenerate (shouldn't happen: the new user msg qualifies) — fall
		// back to v1 semantics rather than send a task-free context.
		return messages
	}

	goal := Message{}
	if len(dialogue) > 0 {
		goal = dialogue[0]
	}
	window := trimDialogueWindow(dialogue)
	// The origin goal belongs to the retained dialogue only when it is the
	// first message in that window. If the window starts later, inject one
	// explicit goal line before the stable dialogue.
	if goal.Role == "user" && (len(window) == 0 || window[0].Content != goal.Content) {
		wire = append(wire, harnessUserMessage(promptSessionGoalPrefix+clip(goal.Content, 400)))
	}
	wire = append(wire, window...)

	// Session state belongs in the volatile suffix. It changes whenever a
	// modified file or checklist entry changes; placing it here preserves the
	// stable system/summary/dialogue prefix. On a first turn with no state,
	// omit it entirely: the elision note adds tokens without adding context.
	modified := sb.ModifiedFiles()
	todos := currentTodosForSession(session)
	if len(messages) > 2 || len(modified) > 0 || len(todos) > 0 {
		wire = append(wire, harnessUserMessage(promptSessionState(modified, todos)))
	}
	wire = append(wire, live...)
	return wire
}
