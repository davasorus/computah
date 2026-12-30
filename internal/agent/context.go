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
//	[session state: modified files, checklist, elision note]
//	[the session's original goal, if it scrolled out of the window]
//	[recent dialogue: user messages + final assistant replies only]
//	[the new user instruction]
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

// distillForSession builds the wire context with state from the active
// session. The compatibility wrapper keeps legacy tests and callers on the
// historical global checklist.
func distillForSession(messages []Message, sb *Sandbox, session *Session) []Message {
	if len(messages) < 2 {
		return messages
	}
	wire := []Message{messages[0]}

	// Session state block: the ground truth that must never scroll away.
	wire = append(wire, harnessUserMessage(promptSessionState(sb.ModifiedFiles(), currentTodosForSession(session))))
	if summary, ok := compactCarryOver(messages[1:]); ok {
		wire = append(wire, summary)
	}

	// Dialogue window: real user messages and FINAL assistant replies only.
	// No tool results, no tool-calling assistant messages, no synthetic
	// harness prompts — by construction the wire cannot contain half of a
	// call/result pair or mistake harness feedback for user intent.
	body := messages[1:]
	trail := trailingHarnessMessages(body)
	dialogue := dialogueMessages(body[:len(body)-len(trail)])
	if len(dialogue) == 0 && len(trail) == 0 {
		// Degenerate (shouldn't happen: the new user msg qualifies) — fall
		// back to v1 semantics rather than send a task-free context.
		return messages
	}
	// The session's original goal survives even when the window slides past
	// it — small models drift without it (same reasoning as the turn anchor).
	if len(dialogue) > 0 {
		goal := dialogue[0]
		window := dialogue
		for len(window) > contextV2Window || (len(window) > 1 && estimateTokens(window) > distillBudget) {
			window = window[1:]
		}
		if window[0].Content != goal.Content {
			wire = append(wire, harnessUserMessage(promptSessionGoalPrefix+clip(goal.Content, 400)))
		}
		wire = append(wire, window...)
	}
	// A trailing harness message is the live control instruction for this
	// request (verify feedback, plan approval). It must remain last.
	return append(wire, trail...)
}
