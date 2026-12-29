package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/md"
)

// parseInlineToolCalls extracts tool calls a model emitted as JSON in its text
// (in ```json fences or raw) instead of the structured tool_calls field.
// Dormant with models that emit native calls (Gemma does); kept as insurance
// for any future model whose chat template lacks tool support.
func parseInlineToolCalls(content string) []ToolCall {
	var calls []ToolCall
	for _, chunk := range strings.Split(content, "```") {
		chunk = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(chunk), "json"))
		if !strings.HasPrefix(chunk, "{") {
			continue
		}
		var raw struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(chunk), &raw); err != nil || raw.Name == "" {
			continue
		}
		args, _ := json.Marshal(raw.Arguments)
		var tc ToolCall
		tc.ID = fmt.Sprintf("inline_%d", len(calls))
		tc.Type = "function"
		tc.Function.Name = raw.Name
		tc.Function.Arguments = string(args)
		calls = append(calls, tc)
	}
	return calls
}

// turnPolicy is the request-scoped execution policy for one turn. Plan mode
// used to be a package global toggled around the planning call, so a
// concurrent turn could observe read-only mode (or lose it) depending on
// timing. Carrying it as a value keeps each turn's tool policy isolated.
type turnPolicy struct {
	plan          bool
	noTools       bool
	maxModelTurns int
	modelTurns    *int
}

// errMaxModelTurns stops a one-shot run before another model request would
// exceed the caller's --max-turns budget.
var errMaxModelTurns = errors.New("model turn limit reached")

// interrupt receives SIGINT (Ctrl+C). During a turn it aborts the in-flight
// request; at the prompt it does nothing (Ctrl+D exits). Access goes through
// interruptChan so tests can install an isolated channel without racing a
// watcher that is finishing a prior turn.
var interruptState struct {
	sync.RWMutex
	ch chan os.Signal
}

func init() {
	interruptState.ch = make(chan os.Signal, 1)
}

func interruptChan() chan os.Signal {
	interruptState.RLock()
	defer interruptState.RUnlock()
	return interruptState.ch
}

func setInterruptChanForTest(ch chan os.Signal) {
	interruptState.Lock()
	interruptState.ch = ch
	interruptState.Unlock()
}

// interruptibleChat runs chat() with a context that Ctrl+C cancels. Returns
// (message, finish reason, interrupted, err).
func interruptibleChat(baseURL, model string, messages []Message, onToken func(string)) (Message, string, bool, error) {
	return interruptibleChatWithCallbacks(baseURL, model, messages, onToken, streamCallbacks{}, turnPolicy{})
}

func interruptibleChatWithCallbacks(baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, bool, error) {
	return interruptibleChatContextWithCallbacks(RuntimeContext(), baseURL, model, messages, onToken, cb, policy)
}

func interruptibleChatContextWithCallbacks(parent context.Context, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, bool, error) {
	return interruptibleChatContextWithCallbacksSession(parent, RuntimeFromContext(parent), SessionFromContext(parent), baseURL, model, messages, onToken, cb, policy)
}

func interruptibleChatContextWithCallbacksSession(parent context.Context, rt *Runtime, session *Session, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, bool, error) {
	parent = withSessionContext(parent, rt, session)
	// Drain any stale Ctrl+C pressed at the prompt or during a command —
	// otherwise it would instantly cancel this fresh request.
	ctx, cancel := interruptContext(parent)
	defer cancel()
	reply, finish, err := chatWithCallbacksSession(ctx, rt, session, baseURL, model, messages, onToken, cb, policy)
	if ctx.Err() == context.Canceled {
		// Keep whatever streamed: the model's partial reply is often its
		// CONCLUSION — interrupts land right when the user has seen enough,
		// which is typically the moment the model finally decided.
		return reply, finish, true, nil
	}
	return reply, finish, false, err
}

// streamChat wraps interruptibleChat with the spinner: an animated status
// line runs until the first token (or the tool calls) arrive, then vanishes.
func streamChat(baseURL, model string, messages []Message) (Message, string, bool, error) {
	return streamChatWithPolicy(baseURL, model, messages, turnPolicy{})
}

func streamChatWithPolicy(baseURL, model string, messages []Message, policy turnPolicy) (Message, string, bool, error) {
	return streamChatContextWithPolicy(RuntimeContext(), baseURL, model, messages, policy)
}

func streamChatContextWithPolicy(ctx context.Context, baseURL, model string, messages []Message, policy turnPolicy) (Message, string, bool, error) {
	return streamChatContextWithPolicySession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, messages, policy)
}

func streamChatContextWithPolicySession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, messages []Message, policy turnPolicy) (Message, string, bool, error) {
	ctx = withSessionContext(ctx, rt, session)
	if policy.maxModelTurns > 0 {
		if policy.modelTurns == nil {
			return Message{}, "", false, errors.New("model turn budget is not initialized")
		}
		if *policy.modelTurns >= policy.maxModelTurns {
			return Message{}, "", false, fmt.Errorf("%w (%d)", errMaxModelTurns, policy.maxModelTurns)
		}
		(*policy.modelTurns)++
	}
	maxAttempts := chatRetryAttempts
	var reply Message
	var finish string
	var intr bool
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		streamed := false
		mdw := md.NewMDWriterWithOptions(EngineWriter(), useColor && !liveStreamSuppressed(), func(line string) {
			if !liveStreamSuppressed() {
				core.EmitAssistant(line)
			}
		})
		sp := startSpinner(thinkingLabels[rand.Intn(len(thinkingLabels))])
		// Surface tool-call generation on the spinner: without this, a long
		// (or runaway) call is silent — no tokens print, nothing moves.
		cb := streamCallbacks{
			onToolProgress: func(name string, chars int) {
				sp.SetLabel(fmt.Sprintf("writing %s call (~%d tokens)", name, chars/4))
			},
			onReasoning: func(chars int) {
				sp.SetLabel(fmt.Sprintf("thinking (~%d tokens)", chars/4))
				emitThinking(fmt.Sprintf("thinking (~%d tokens)", chars/4))
			},
		}
		reply, finish, intr, err = interruptibleChatContextWithCallbacksSession(ctx, rt, session, baseURL, model, messages, func(tok string) {
			streamed = true
			sp.Stop()
			mdw.Write(tok)
		}, cb, policy)
		sp.Stop()
		mdw.Flush()
		// Retry only when: it failed, wasn't a user interrupt, nothing was
		// printed yet (retrying after partial output would duplicate it),
		// and the failure is classified as worth retrying — a fatal error
		// (bad model, malformed request, HTTP 4xx) surfaces immediately
		// instead of waiting out a pointless 1-second sleep first.
		if err != nil && !intr && !streamed {
			if !retryable(err) {
				// Let the caller report the terminal error once. Printing here
				// and in the turn loop produced duplicate failures.
				break
			}
			if attempt < maxAttempts {
				core.EmitStatus(fmt.Sprintf("  (request failed: %v — retrying once)", err))
				select {
				case <-ctx.Done():
					return reply, finish, true, nil
				case <-time.After(time.Second):
				}
				continue
			}
		}
		break
	}
	return reply, finish, intr, err
}

// runTurn is the agent loop: send the conversation, stream the reply,
// execute any tool calls (read-only ones concurrently), append results, and
// repeat until the model answers with plain text. No iteration cap by
// design — the loop breaker and the user's Ctrl+C are the exits.
//
// RunTurn keeps the historical message-only signature for callers that
// render the transcript themselves. The controller uses runTurnResult so a
// terminal model failure cannot be mistaken for a successful empty reply.
func RunTurn(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) []Message {
	out, _ := runTurnResult(baseURL, model, sb, st, messages)
	return out
}

// runTurnContextWithSession runs a turn with explicit runtime/session
// ownership. The legacy wrapper derives both from the context.
func runTurnContextWithSession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) []Message {
	out, _ := runTurnContextResultWithPolicySession(ctx, rt, session, baseURL, model, sb, st, messages, turnPolicy{})
	return out
}

func runTurnContext(ctx context.Context, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) []Message {
	out, _ := runTurnContextResultWithPolicy(ctx, baseURL, model, sb, st, messages, turnPolicy{})
	return out
}

func runTurnResult(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message) ([]Message, error) {
	return runTurnResultWithPolicy(baseURL, model, sb, st, messages, turnPolicy{})
}

func runTurnResultWithPolicy(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, policy turnPolicy) ([]Message, error) {
	return runTurnContextResultWithPolicy(RuntimeContext(), baseURL, model, sb, st, messages, policy)
}

func runTurnContextResultWithPolicy(ctx context.Context, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, policy turnPolicy) ([]Message, error) {
	return runTurnContextResultWithPolicySession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, sb, st, messages, policy)
}

func runTurnContextResultWithPolicySession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, policy turnPolicy) ([]Message, error) {
	ctx = withSessionContext(ctx, rt, session)
	if rt.ContextV2() {
		// The model sees a rebuilt wire context, but callers always receive
		// the canonical transcript back: the wire prefix is replaced with
		// the original messages and only newly produced messages are
		// appended. Plan and verify turns use this same boundary.
		wire := distill(messages, sb)
		core.EmitStatusC(cDim, fmt.Sprintf("  (context v2: sending %s tokens distilled from %s)",
			formatTokenEstimate(estimateTokens(wire)), formatTokenEstimate(estimateTokens(messages))))
		out, err := runTurnContextLoopSession(ctx, rt, session, baseURL, model, sb, &SessionStore{}, wire, policy)
		base := len(wire)
		if base > len(out) {
			base = len(out)
		}
		// Keep the caller's transcript backing array untouched. Appending
		// the new suffix to a fresh slice also makes the returned canonical
		// transcript independent of the wire prefix.
		canonical := make([]Message, len(messages), len(messages)+len(out)-base)
		copy(canonical, messages)
		return append(canonical, out[base:]...), err
	}
	return runTurnContextLoopSession(ctx, rt, session, baseURL, model, sb, st, messages, policy)
}

func runTurnContextLoop(ctx context.Context, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, policy turnPolicy) ([]Message, error) {
	return runTurnContextLoopSession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, sb, st, messages, policy)
}

func runTurnContextLoopSession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, policy turnPolicy) ([]Message, error) {
	ctx = withSessionContext(ctx, rt, session)
	if policy.maxModelTurns > 0 && policy.modelTurns == nil {
		turns := 0
		policy.modelTurns = &turns
	}
	lastCall := ""      // signature of the previous single tool call, to break retry loops
	lastErr := false    // whether that call's result was an error
	breakerFires := 0   // per-turn count of refused repeats (stage 1 redirects, stage 2 stops)
	capNudges := 0      // per-turn count of act-now nudges after cap-truncated deliberation
	repeatRefusals := 0 // per-turn count of refused identical successful read-only calls
	iters := 0          // tool-loop iterations this turn (soft check-in, hard budget)
	var recentSigs []string
	// The task anchor: what this turn is FOR. Small models drift when the
	// instruction is twenty tool-results back; the anchor is re-injected at
	// the soft check-in so the turn's purpose can't scroll out of mind.
	// Harness messages may trail the last real instruction (e.g. resumed
	// transcripts), so skip synthetic origins.
	anchor := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && messages[i].Origin != OriginHarness {
			anchor = messages[i].Content
			if len(anchor) > 300 {
				anchor = anchor[:300] + "…"
			}
			break
		}
	}
	for {
		iters++
		if ctx.Err() != nil {
			if RuntimeStopped() {
				return messages, context.Canceled
			}
			core.EmitStatus("\n(turn interrupted — back to you)")
			messages = append(messages, harnessUserMessage(promptTurnInterrupted(anchor)))
			return messages, nil
		}
		// Soft check-in: by iteration 15 a turn is either deep in legitimate
		// work or wandering — the anchor tells the model which, because the
		// original instruction has long since scrolled out of attention.
		if iters == 15 || iters == 28 {
			messages = append(messages, harnessUserMessage(promptProgressCheck(iters, anchor, currentTodosForSession(session))))
			core.EmitStatus(fmt.Sprintf("  (progress check injected at %d calls)", iters))
		}
		// Hard budget: past this, the turn ends with an accounting rather
		// than wandering forever. Config "max_turn_iters"; generous default
		// because legitimate big refactors are long — this is a circuit
		// breaker, not a leash.
		if iters > maxTurnIters {
			core.EmitError(fmt.Sprintf("  (turn budget: %d tool calls — stopping)", maxTurnIters))
			messages = append(messages, harnessUserMessage(promptTurnBudgetReached()))
			final, _, intr, err := streamChatContextWithPolicySession(ctx, rt, session, baseURL, model, messages, policy)
			if err != nil {
				return messages, err
			}
			if !intr {
				messages = append(messages, final)
				outputLine("")
			}
			return messages, nil
		}
		// Persist before any shrinking below: the session file must always
		// hold full-fidelity content, and a crash mid-turn then loses at
		// most the in-flight request, not the tool results that led to it.
		st.Append(messages)
		// Mid-turn context safety: one exploratory turn (tree + searches +
		// big command outputs) can blow past the budget between user turns,
		// where auto-compact never gets a chance to run. manageContext is a
		// no-op below the budget (see its KV-cache note).
		messages = manageContext(messages)
		reply, finish, interrupted, err := streamChatContextWithPolicySession(ctx, rt, session, baseURL, model, messages, policy)
		if interrupted {
			// Half-assembled tool calls are dangerous and always dropped —
			// but partial CONTENT is kept: the reply the user interrupted is
			// often the model's just-reached conclusion, and discarding it
			// forced the user to re-explain intent after every Ctrl+C. With
			// it preserved (plus the task anchor in the marker), a bare
			// "continue" or a one-line correction resumes from where the
			// model actually was.
			core.EmitStatus("\n(turn interrupted — back to you)")
			if strings.TrimSpace(reply.Content) != "" {
				reply.ToolCalls = nil
				reply.Content += "\n[reply cut off here by the user's interrupt]"
				messages = append(messages, reply)
			}
			messages = append(messages, harnessUserMessage(promptTurnInterrupted(anchor)))
			return messages, nil
		}
		if err != nil {
			return messages, err
		}
		messages = append(messages, reply)
		if reply.Content != "" {
			outputLine("") // finish the streamed line(s)
		}

		// Native structured tool calls: execute all (results are keyed by id).
		if len(reply.ToolCalls) > 0 {
			// Loop breaker (native path), two-stage. A model re-issuing the
			// exact same single call after seeing it fail can't recover by
			// repetition — and with no iteration cap, that's an infinite
			// loop. Stage 1: refuse the call but keep the turn ALIVE with
			// corrective guidance — in practice the model usually has a
			// viable plan B (rewrite the file) and cutting the turn there
			// just forces the user to type "continue". Stage 2 (it repeats
			// AGAIN): refuse, let it explain once, hand control back.
			if len(reply.ToolCalls) == 1 {
				sig := reply.ToolCalls[0].Function.Name + reply.ToolCalls[0].Function.Arguments
				recentSigs = append(recentSigs, sig)
				if len(recentSigs) > 8 {
					recentSigs = recentSigs[len(recentSigs)-8:]
				}
				if sig == lastCall && lastErr {
					breakerFires++
					if breakerFires == 1 {
						emitLineC(cYellow, "  (refused: identical to the call that just failed — redirecting)")
						messages = append(messages, Message{
							Role:       "tool",
							ToolCallID: reply.ToolCalls[0].ID,
							Content:    promptIdenticalFailedCallRedirect(),
						})
						continue
					}
					emitLineC(cRed, "  (stopped: model repeated the same failed tool call again)")
					messages = append(messages, Message{
						Role:       "tool",
						ToolCallID: reply.ToolCalls[0].ID,
						Content:    promptIdenticalFailedCallStop(),
					})
					final, _, intr, err := streamChatContextWithPolicySession(ctx, rt, session, baseURL, model, messages, policy)
					if err != nil {
						return messages, err
					}
					if !intr {
						messages = append(messages, final)
						outputLine("")
					}
					return messages, nil
				}
				// Success-repeat, WINDOWED: an identical read-only call
				// repeated anywhere in the recent window cannot produce new
				// information — and the observed loops aren't back-to-back,
				// they're the same search with two other calls between
				// (A-B-A-B cycles, the grep issued four times across a
				// turn). Third occurrence in the window gets refused. Only
				// side-effect-free calls: repeating a mutating command can
				// be deliberate.
				if sigCount(recentSigs[:len(recentSigs)-1], sig) >= 2 && repeatRefusals < 2 && isIdempotentCallForRuntime(reply.ToolCalls[0], rt, sb.Root) {
					repeatRefusals++
					emitLineC(cYellow, "  (refused: identical to the previous call — its result is already above)")
					messages = append(messages, Message{
						Role:       "tool",
						ToolCallID: reply.ToolCalls[0].ID,
						Content:    promptIdenticalSuccessRefusal(),
					})
					continue
				}
			}
			// Read-only tools are side-effect-free and can run concurrently
			// when the model batches them (common during exploration). Tools
			// that write, run commands, or prompt the user must stay
			// sequential and in order. Results are always appended in the
			// model's original call order, so tool_call_ids line up.
			tool := rt.ToolRegistry()
			results := make([]string, len(reply.ToolCalls))
			var wg sync.WaitGroup
			for i, call := range reply.ToolCalls {
				args, argErr := decodeToolArguments(call.Function.Name, call.Function.Arguments)
				if argErr != nil {
					emitToolCall(call.Function.Name, toolCallDisplay(call.Function.Name, call.Function.Arguments))
					results[i] = argErr.Error()
					continue
				}
				emitToolCall(call.Function.Name, toolCallDisplay(call.Function.Name, call.Function.Arguments))
				if tool.isReadOnly(call.Function.Name) {
					wg.Add(1)
					go func(idx int, name string, a map[string]any) {
						defer wg.Done()
						results[idx] = sb.executeContext(ctx, name, a, false, policy)
					}(i, call.Function.Name, args)
				} else {
					// Wait for any in-flight parallel reads to finish before a
					// side-effecting call, so ordering of effects is preserved.
					wg.Wait()
					results[i] = sb.executeContext(ctx, call.Function.Name, args, false, policy)
				}
			}
			wg.Wait()
			for i, call := range reply.ToolCalls {
				emitToolResultSummary(call.Function.Name, results[i])
				messages = append(messages, Message{
					Role:       "tool",
					ToolCallID: call.ID,
					Content:    results[i],
				})
			}
			if len(reply.ToolCalls) == 1 {
				lastCall = reply.ToolCalls[0].Function.Name + reply.ToolCalls[0].Function.Arguments
				lastErr = strings.HasPrefix(results[0], "ERROR")
			} else {
				lastCall, lastErr = "", false // a batch is fresh progress
			}
			continue
		}

		// Fallback: tool calls emitted as JSON in the text. Execute ONLY the
		// first one — later calls in the same response were planned before
		// seeing results, so their arguments are speculative.
		if inline := parseInlineToolCalls(reply.Content); len(inline) > 0 {
			call := inline[0]

			// Loop breaker: a model that repeats the exact same call after
			// seeing its error can't recover on its own. Stop, tell it to
			// explain itself, and hand control back to the user.
			sig := call.Function.Name + call.Function.Arguments
			if sig == lastCall {
				emitLineC(cRed, "\n(stopped: model repeated the same failed tool call)\n")
				messages = append(messages, harnessUserMessage(promptInlineRepeatedCallStop()))
				final, _, intr, err := streamChatContextWithPolicySession(ctx, rt, session, baseURL, model, messages, policy)
				if err != nil {
					return messages, err
				}
				if !intr {
					messages = append(messages, final)
					outputLine("")
				}
				return messages, nil
			}
			lastCall = sig

			emitToolCallInline(call.Function.Name, toolCallDisplay(call.Function.Name, call.Function.Arguments))
			args, argErr := decodeToolArguments(call.Function.Name, call.Function.Arguments)
			if argErr != nil {
				result := argErr.Error()
				emitToolResultSummary(call.Function.Name, result)
				lastErr = true
				messages = append(messages, harnessUserMessage(promptInlineToolResult(call.Function.Name, result, len(inline) > 1)))
				continue
			}
			result := sb.executeContext(ctx, call.Function.Name, args, false, policy)

			// No real tool_call_id exists on the assistant message, so feed
			// the result back as a user message; a role=tool message without
			// a matching id can be rejected or mangled by the template.
			messages = append(messages, harnessUserMessage(promptInlineToolResult(call.Function.Name, result, len(inline) > 1)))
			continue
		}

		// Cap-stall recovery: a reasoning model can burn the entire
		// generation budget deliberating and get truncated BEFORE its first
		// tool call — all thinking, no action, turn over. (Observed: 8192
		// tokens re-litigating a two-function fix, twice in a row, zero
		// edits.) Ending the turn there wastes everything the model just
		// worked out; a direct order to act usually converts it. Bounded at
		// two nudges — past that the model is stuck and the user should see.
		if finish == "length" && capNudges < capNudgeLimit {
			capNudges++
			emitLineC(cYellow, "  (cap reached mid-deliberation with no action — nudging the model to act)")
			messages = append(messages, harnessUserMessage(promptCapStallNudge()))
			continue
		}

		// Plain text (already streamed live): end of turn.
		return messages, nil
	}
}

// maxTurnIters is the hard per-turn tool-call budget (config "max_turn_iters").
var maxTurnIters = 40

// chatRetryAttempts is how many times streamChat retries a transient
// failure before giving up (config "chat_retry_attempts").
var chatRetryAttempts = 2

// capNudgeLimit is the max number of per-turn act-now nudges issued after
// cap-truncated deliberation (config "cap_nudge_limit").
var capNudgeLimit = 2

// sigCount counts occurrences of sig in the window.
func sigCount(window []string, sig string) int {
	n := 0
	for _, s := range window {
		if s == sig {
			n++
		}
	}
	return n
}

// isIdempotentCall reports whether repeating this exact call cannot change
// anything: read-only tools always, and run_command only when the command is
// on the auto-approved (read-only) allowlist. A repeated mutating command —
// rerunning a flaky test, retrying a migration — can be intentional and is
// never refused.
// isIdempotentCall is the compatibility form for tests and legacy callers.
func isIdempotentCall(tc ToolCall) bool {
	return isIdempotentCallForRuntime(tc, DefaultRuntime(), curRoot)
}

func isIdempotentCallForRuntime(tc ToolCall, rt *Runtime, root string) bool {
	if rt.ToolRegistry().isReadOnly(tc.Function.Name) {
		return true
	}
	if tc.Function.Name != "run_command" {
		return false
	}
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal([]byte(tc.Function.Arguments), &a) != nil {
		return false
	}
	return builtinAutoApprovedIn(strings.TrimSpace(a.Command), root)
}

// readOnlyTools are side-effect-free and safe to run concurrently when the
// model batches them in one turn. Everything else (write_file, edit_file,
// run_command, fetch_url, spawn_task, MCP tools) can mutate state or prompt
// the user, so it runs sequentially in call order.
var readOnlyTools = map[string]bool{
	"read_file":    true,
	"list_dir":     true,
	"search_files": true,
	"tree":         true,
	"glob":         true,
}

// ---------- Plan mode ----------

// currentTools returns the tool schemas for the next request, honoring the
// turn's policy. Used by chat() instead of the raw global. The schema slice
// and all classification reads are protected against MCP reconnect updates.
func currentTools(policy turnPolicy) []map[string]any {
	return legacyCurrentTools(policy)
}

func legacyCurrentTools(policy turnPolicy) []map[string]any {
	registryMu.RLock()
	defer registryMu.RUnlock()
	if policy.noTools {
		return nil
	}
	if !policy.plan {
		out := make([]map[string]any, len(tools))
		copy(out, tools)
		return out
	}
	var ro []map[string]any
	for _, t := range tools {
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		if name, _ := fn["name"].(string); readOnlyTools[name] {
			ro = append(ro, t)
		}
	}
	return ro
}

// runPlanContextTurnResult explores read-only, produces a plan, and on approval
// executes it as a normal turn (verify loop applies via the caller's flow).
// The approval question goes through the active frontend; it must never read
// terminal input directly while the TUI or web frontend owns the session.
// The plan exploration and approved execution use separate models because
// planning may route to a stronger model.
func runPlanContextTurnResult(ctx context.Context, baseURL, planModelName, execModelName string, sb *Sandbox, st *SessionStore, messages []Message, task string) ([]Message, error) {
	return runPlanContextTurnResultSession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, planModelName, execModelName, sb, st, messages, task)
}

func runPlanContextTurnResultSession(ctx context.Context, rt *Runtime, session *Session, baseURL, planModelName, execModelName string, sb *Sandbox, st *SessionStore, messages []Message, task string) ([]Message, error) {
	messages = append(messages, userMessage(promptPlanModeTask(task)))
	messages, err := runTurnContextResultWithPolicySession(ctx, rt, session, baseURL, planModelName, sb, st, messages, turnPolicy{plan: true})
	st.Append(messages)
	if err != nil {
		return messages, err
	}
	ans, ok := askPlanApprovalForRuntime(rt)
	if !ok {
		return messages, nil
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		messages = append(messages, harnessUserMessage(promptPlanApproved()))
		return runTurnContextResultWithPolicySession(ctx, rt, session, baseURL, execModelName, sb, st, messages, turnPolicy{})
	case "edit":
		note, nok := askPlanEditForRuntime(rt)
		if !nok || strings.TrimSpace(note) == "" {
			return messages, nil
		}
		return runPlanContextTurnResultSession(ctx, rt, session, baseURL, planModelName, execModelName, sb, st, messages, "Revise the previous plan: "+note)
	default:
		emitLine("(plan kept in context, nothing executed — refine it or /plan again)")
		return messages, nil
	}
}

// askPlanApproval uses the active frontend's approval channel. TUI and
// headless only offer execute/deny; the terminal keeps the edit option.
func askPlanApproval() (string, bool) {
	return askPlanApprovalForRuntime(DefaultRuntime())
}

func askPlanApprovalForRuntime(rt *Runtime) (string, bool) {
	mode := rt.Approvals().modeForRequest()
	if mode == approvalTerminal {
		panel := approvalPanel("Plan approval", [][2]string{
			{"action", "Execute the plan shown above."},
		}, "[y] execute plan   [edit] revise   [n] keep plan only")
		emitLineC(cCyan, panel)
		return askLine(shortPrompt("Execute plan? [y/N/edit]"))
	}
	switch rt.Approvals().requestWithoutAlways("execute this plan? [y/N] ", "plan") {
	case approveOnce, approveAlways:
		return "y", true
	default:
		return "n", true
	}
}

func askPlanEdit() (string, bool) {
	return askPlanEditForRuntime(DefaultRuntime())
}

func askPlanEditForRuntime(rt *Runtime) (string, bool) {
	if rt.Approvals().modeForRequest() != approvalTerminal {
		emitLine("(plan edit needs the terminal — run /plan in the REPL to revise the plan)")
		return "", false
	}
	return askLine("what should change about the plan? ")
}

// ---------- Verify loop ----------

// runVerifyLoop closes the loop against ground truth: when a turn modified
// files and a verify command is configured, the HARNESS (not the model) runs
// it, and failures are fed back as a new turn — up to maxFixAttempts times.
// This converts "a model that edits files" into "a system that converges on
// working code": the model's claim of being done is checked, every time.
// If a fix attempt modifies nothing, retrying is pointless and control
// returns to the user immediately.
func RunVerifyLoop(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, modifiedBefore int) []Message {
	out, _ := runVerifyLoopResult(baseURL, model, sb, st, messages, modifiedBefore)
	return out
}

type verifyTurnRunner func(messages []Message) []Message

func runVerifyLoopResult(baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, modifiedBefore int) ([]Message, error) {
	return runVerifyLoopWithRunner(RuntimeContext(), baseURL, model, sb, st, messages, modifiedBefore, func(msgs []Message) []Message {
		return runTurn(baseURL, model, sb, st, msgs)
	})
}

func runVerifyContextLoopResult(ctx context.Context, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, modifiedBefore int) ([]Message, error) {
	return runVerifyContextLoopResultSession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, sb, st, messages, modifiedBefore)
}

func runVerifyContextLoopResultSession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, modifiedBefore int) ([]Message, error) {
	return runVerifyLoopWithRunner(ctx, baseURL, model, sb, st, messages, modifiedBefore, func(msgs []Message) []Message {
		return runTurnContextWithSession(ctx, rt, session, baseURL, model, sb, st, msgs)
	})
}

func runVerifyLoopWithRunner(ctx context.Context, baseURL, model string, sb *Sandbox, st *SessionStore, messages []Message, modifiedBefore int, run verifyTurnRunner) ([]Message, error) {
	rt := RuntimeFromContext(ctx)
	verifyCmd := rt.VerifyCommand()
	if verifyCmd == "" || sb.MutationSeq() == modifiedBefore {
		return messages, nil
	}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			if RuntimeStopped() {
				return messages, context.Canceled
			}
			return messages, nil
		}
		emitLineC(cDim, "  $ "+verifyCmd+" (verify)")
		out, code, err := ExecShellContext(ctx, verifyCmd, sb.Root, true)
		if err == nil && code == 0 {
			emitLineC(cGreen, "  ✓ verify passed")
			return messages, nil
		}
		if ctx.Err() != nil {
			if RuntimeStopped() {
				return messages, context.Canceled
			}
			emitLineC(cDim, "  (verify interrupted)")
			return messages, nil
		}
		detail := fmt.Sprintf("exit %d", code)
		if err != nil {
			detail = err.Error()
		}
		emitLineC(cRed, "  ✗ verify failed ("+detail+")")
		if attempt >= maxFixAttempts {
			emitLineC(cYellow, "  (verify still failing after fix attempts — over to you)")
			return messages, nil
		}
		// Parsed failures give the model a target (failing tests +
		// file:line assertions, or the compiler error lines) instead of a
		// wall of output; the raw tail follows as backup.
		parsed := core.ParseTestFailures(out)
		outputTail := tail(out, 4096)
		if parsed != "" {
			outputTail = tail(out, 2048)
		}
		feedback := promptVerifyFeedback(verifyCmd, detail, parsed, outputTail)
		messages = append(messages, harnessUserMessage(feedback))
		before := sb.MutationSeq()
		messages = run(messages)
		st.Append(messages)
		if sb.MutationSeq() == before {
			emitLineC(cYellow, "  (fix attempt changed no files — stopping verify retries)")
			return messages, nil
		}
	}
}

// ---------- Subtasks ----------

// maxFixAttempts caps verify-loop fix retries (config "max_fix_attempts").
var maxFixAttempts = 2

// subtaskMaxDepth caps subtask nesting (config "subtask_max_depth").
var subtaskMaxDepth = 1

// spawnDepth guards against subtasks spawning subtasks: one level is
// decomposition, two is the model disappearing up its own recursion.
var spawnDepth int

// toolSpawnTask runs a self-contained subtask in a FRESH context: a new
// message list with the same system prompt and tools, sharing the Sandbox
// (so backups, Modified tracking, and guards still apply). Only the final
// summary returns to the parent. This is the real fix for context growth on
// big tasks — exploration garbage from step 1 never pollutes step 8 — and
// it's why elision/compaction are palliatives once this exists.
func toolSpawnTask(s *Sandbox, a toolArgs) string {
	task := strings.TrimSpace(a.str("task"))
	if task == "" {
		return "ERROR: task must describe the subtask to perform"
	}
	rt := a.runtime()
	session := a.session()
	if session == nil || session.legacy {
		if spawnDepth >= subtaskMaxDepth {
			return "ERROR: subtasks cannot spawn further subtasks — do this work directly"
		}
		spawnDepth++
		defer func() { spawnDepth-- }()
	} else {
		session.spawnMu.Lock()
		if session.spawnDepth >= subtaskMaxDepth {
			session.spawnMu.Unlock()
			return "ERROR: subtasks cannot spawn further subtasks — do this work directly"
		}
		session.spawnDepth++
		session.spawnMu.Unlock()
		defer func() {
			session.spawnMu.Lock()
			session.spawnDepth--
			session.spawnMu.Unlock()
		}()
	}

	subModel := rt.Model()
	if subModel == "" {
		subModel = runtimeModel()
	}
	rolePrompt := promptSubtaskRole()
	label := "subtask"
	if roleName := strings.TrimSpace(a.str("role")); roleName != "" {
		role, ok := agentRoles[roleName]
		if !ok {
			return fmt.Sprintf("ERROR: no agent role %q — available: %s. Omit role to run a plain subtask.", roleName, roleNames())
		}
		rolePrompt += "\n\nYour role for this subtask:\n" + role.Prompt
		if role.Model != "" {
			subModel = role.Model
		}
		label = "subtask [" + roleName + "]"
	}
	emitLineC(cCyan, "  ⧉ "+label+": "+preview(task))
	sub := []Message{
		{Role: "system", Content: buildSystemPrompt(s.Root) + rolePrompt, Origin: OriginSystem},
		userMessage(task),
	}
	// Subtask internals aren't persisted (disabled store) — the parent
	// transcript records the spawn call and the returned summary, and file
	// changes are visible in Modified/.bak as usual.
	sub = runTurnContextWithSession(a.context(), a.runtime(), a.session(), a.runtime().BaseURL(), subModel, s, &SessionStore{}, sub)
	emitLineC(cCyan, "  ⧉ "+label+" finished")
	for i := len(sub) - 1; i >= 0; i-- {
		if sub[i].Role == "assistant" && strings.TrimSpace(sub[i].Content) != "" {
			return sub[i].Content
		}
	}
	return "(subtask completed but produced no summary — check the trace above for what it did)"
}

func roleNames() string {
	if len(agentRoles) == 0 {
		return "(none defined)"
	}
	var names []string
	for n := range agentRoles {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// preview truncates long tool arguments (e.g. full file contents) so trace
