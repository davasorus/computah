package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ---------- OpenAI-compatible API types ----------

// wireMessage is the OpenAI-compatible request shape. Message.Origin is
// persistence/distillation metadata and must not be sent to model servers.
type wireMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ChatRequest struct {
	Model           string           `json:"model"`
	Messages        []wireMessage    `json:"messages"`
	Tools           []map[string]any `json:"tools,omitempty"`
	Stream          bool             `json:"stream"`
	MaxTokens       int              `json:"max_tokens,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"` // low|medium|high — attacks the measured ~90%-of-wall-time thinking cost
}

// wireMessages strips local-only metadata before a request leaves the process.
func wireMessages(messages []Message) []wireMessage {
	out := make([]wireMessage, len(messages))
	for i, m := range messages {
		out[i] = wireMessage{Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
	}
	return out
}

// reasoningEffort / planReasoningEffort control the model's thinking budget
// per request (config "reasoning_effort", "plan_reasoning_effort"; /effort
// changes it live). Plan mode gets its own setting because that's where deep
// thinking EARNS its time; tool-loop turns mostly don't need it. Empty =
// parameter omitted entirely, so servers/models that don't support it see
// nothing new. OpenAI-compatible servers ignore unknown fields, so the worst
// case for an unsupported server is "no effect" — but verify against your
// LM Studio version, and /effort off restores the old behavior instantly.
var (
	reasoningEffort     string
	planReasoningEffort string
)

// currentReasoningEffort applies the request-scoped plan policy to the
// process-level effort configuration.
func currentReasoningEffort(policy turnPolicy) string {
	return currentReasoningEffortForRuntime(DefaultRuntime(), policy)
}

func currentReasoningEffortForRuntime(rt *Runtime, policy turnPolicy) string {
	normal, plan := rt.Efforts()
	if policy.plan && plan != "" {
		return plan
	}
	return normal
}

// maxGenTokens caps a single generation (config "max_tokens", default 8192).
// This is a tripwire, not a sampling knob: an eval transcript showed the
// model generating a runaway tool call for 15 SILENT minutes until the HTTP
// timeout killed the request and discarded everything. A cap converts that
// failure mode into a bounded, visible finish_reason=length the model can
// recover from. 8192 tokens ≈ a 30KB file write — generous for real work.
var maxGenTokens = 8192

// statsTrace prints a per-request timing line (enabled in eval mode).
var statsTrace bool

// ---------- Error classification ----------

// ChatErrorKind classifies why a chat request failed, so callers can decide
// whether retrying is worth it instead of treating every failure alike.
type ChatErrorKind int

const (
	ErrKindUnknown    ChatErrorKind = iota
	ErrKindEncode                   // building the request failed — a code/config bug, not the network
	ErrKindConnection               // dial/TLS/DNS failure reaching the server
	ErrKindTimeout                  // context deadline exceeded
	ErrKindClient                   // HTTP 4xx — the request itself is bad
	ErrKindRateLimit                // HTTP 429 — bad timing, not a bad request
	ErrKindServer                   // HTTP 5xx — the server is unhealthy
	ErrKindStream                   // connection dropped mid-SSE-stream
	ErrKindModel                    // server reported an error object mid-stream (e.g. context length)
	ErrKindMalformed                // too many malformed SSE frames; not an OpenAI-compatible stream
)

// ChatError wraps a chat() failure with enough context for the caller to
// decide retryable vs. fatal without string-matching error messages.
type ChatError struct {
	Kind      ChatErrorKind
	Retryable bool
	Status    int   // HTTP status code, 0 if not applicable
	Err       error // the underlying error
}

func (e *ChatError) Error() string { return e.Err.Error() }
func (e *ChatError) Unwrap() error { return e.Err }

// retryable reports whether err (as returned by chat()) is worth retrying.
// Unclassified errors default to retryable — a safety net matching the
// pre-classification behavior, so nothing regresses if an error path is
// ever missed. Every chat() return site should classify explicitly rather
// than rely on this default.
func retryable(err error) bool {
	var ce *ChatError
	if errors.As(err, &ce) {
		return ce.Retryable
	}
	return true
}

// errStreamModel marks a mid-stream error reported BY THE SERVER (e.g.
// context length exceeded) — usually a real, permanent problem with this
// request, so chat() classifies it as fatal rather than retrying the same
// too-long prompt. Any other parseSSE error (a dropped connection, an I/O
// read failure) is a transient stream break and stays retryable.
var errStreamModel = errors.New("model/server stream error")

// errStreamMalformed marks too many malformed data frames in one SSE
// response. A single bad frame can be a proxy artifact; a bounded run means
// the stream is not an OpenAI-compatible event stream and must fail instead
// of silently returning an empty/partial answer.
var errStreamMalformed = errors.New("malformed SSE stream")

const maxMalformedSSEFrames = 3

// Tool-call deltas are attacker/server-controlled integers and strings. Bound
// both dimensions so a broken or hostile stream fails cleanly instead of
// panicking on a negative index or exhausting memory with a huge one.
const (
	maxSSEToolCalls       = 64
	maxSSEToolCallArgs    = 256 << 10 // bytes per call
	maxSSEToolCallArgsAll = 1 << 20   // bytes across the whole response
	maxSSEEventBytes      = 8 << 20   // one SSE event, including all data: lines
)

// ---------- Tool definitions ----------

func toolDef(name, desc string, props map[string]any, required []string) map[string]any {
	if required == nil {
		required = []string{} // nil marshals to JSON null; strict validators (LM Studio) demand an array
	}
	if props == nil {
		props = map[string]any{}
	}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": desc,
			"parameters": map[string]any{
				"type":       "object",
				"properties": props,
				"required":   required,
			},
		},
	}
}

// ---------- Chat plumbing (streaming) ----------

// apiKey is an optional Bearer token for authenticated OpenAI-compatible
// endpoints (cloud OpenAI, a proxied Anthropic, an authenticated gateway).
// Empty for local servers like LM Studio/Ollama, which need no auth — the
// zero-config local default is preserved. Resolved at startup from config
// "api_key" or the COMPUTAH_API_KEY env var (env wins).
var apiKey string

// setAuth adds the Bearer header when an API key is configured. A no-op for
// local servers, so unauthenticated endpoints see no new header.
func setAuth(req *http.Request) {
	setAuthForRuntime(req, DefaultRuntime())
}

func setAuthForRuntime(req *http.Request, rt *Runtime) {
	if key := rt.APIKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

// httpClient has NO overall wall-clock timeout. A local model on Vulkan can
// legitimately take many minutes on a long generation, and a laptop suspend
// (or a locked workstation that is paused rather than powered off) freezes
// this process while the monotonic clock keeps running. http.Client.Timeout
// counts that suspended time, so a 15-minute cap turned "close the lid, come
// back later" into a dead turn.
//
// Bound only connection setup. Response headers are deliberately unbounded:
// a local model may spend minutes evaluating a large prompt before it emits
// the first header/byte, and that wait must not include host suspend time.
// Dead established connections are detected by TCP keep-alive; streamed
// bodies are bounded by the SSE scanner's size limits and by the user's
// Ctrl+C / runtime cancellation, not by elapsed wall time.
var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	},
}

// chat sends the conversation and streams the reply. Text tokens are printed
// live via onToken as they arrive; tool-call fragments are accumulated and
// returned assembled on the final Message. Cancelling ctx aborts the request
// mid-stream — the server sees the disconnect and stops generating.
func chat(ctx context.Context, baseURL, model string, messages []Message, onToken func(string)) (Message, string, error) {
	return chatWithCallbacks(ctx, baseURL, model, messages, onToken, streamCallbacks{}, turnPolicy{})
}

func chatWithCallbacks(ctx context.Context, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, error) {
	return chatWithCallbacksSession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, messages, onToken, cb, policy)
}

func chatWithCallbacksSession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, error) {
	ctx = withSessionContext(ctx, rt, session)
	req := ChatRequest{
		Model:           model,
		Messages:        wireMessages(messages),
		Tools:           rt.ToolRegistry().currentTools(policy),
		Stream:          true,
		MaxTokens:       maxGenTokens,
		ReasoningEffort: currentReasoningEffortForRuntime(rt, policy),
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, "", &ChatError{Kind: ErrKindEncode, Retryable: false, Err: err}
	}
	start := time.Now()
	var firstByte time.Time
	promptTok := estimateTokens(messages)
	httpReq, err := http.NewRequestWithContext(ctx, "POST", baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Message{}, "", &ChatError{Kind: ErrKindEncode, Retryable: false, Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	setAuthForRuntime(httpReq, rt)
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		kind := ErrKindConnection
		if errors.Is(err, context.DeadlineExceeded) {
			kind = ErrKindTimeout
		}
		return Message{}, "", &ChatError{Kind: kind, Retryable: true, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		// Non-streaming error body (bad request, model not found, ...).
		var e struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var msgErr error
		if json.Unmarshal(raw, &e) == nil && e.Error != nil {
			msgErr = fmt.Errorf("server: %s", e.Error.Message)
		} else {
			msgErr = fmt.Errorf("server returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		ce := &ChatError{Status: resp.StatusCode, Err: msgErr}
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			ce.Kind, ce.Retryable = ErrKindRateLimit, true
		case resp.StatusCode >= 500:
			ce.Kind, ce.Retryable = ErrKindServer, true
		default:
			ce.Kind, ce.Retryable = ErrKindClient, false
		}
		return Message{}, "", ce
	}

	cb.onFirstByte = func() { firstByte = time.Now() } // any delta, incl. reasoning
	msg, finish, think, err := parseSSEWithCallbacks(resp.Body, onToken, cb)
	// Record throughput even on error/interrupt — partial requests cost real
	// time too. TTFB defaults to total when no byte ever arrived.
	end := time.Now()
	if firstByte.IsZero() {
		firstByte = end
	}
	genTok := (len(msg.Content) + toolCallChars(msg)) / 4
	thinkTok := think.chars / 4
	session.stats.record(promptTok, genTok, thinkTok, firstByte.Sub(start), end.Sub(start))
	if statsTrace {
		// Per-request line (eval mode): the KV-cache diagnostic. With prefix
		// reuse working, ttfb collapses after request 1 of a turn because
		// only the new suffix processes; a flat-high ttfb on every request
		// means the server is reprocessing the whole prompt each time.
		emitStats(fmt.Sprintf("    req: ~%dk prompt · ttfb %s · think %d tok · gen %d tok · total %s",
			promptTok/1000, firstByte.Sub(start).Round(100*time.Millisecond),
			thinkTok, genTok, end.Sub(start).Round(100*time.Millisecond)),
			map[string]string{
				"prompt_k": fmt.Sprintf("%d", promptTok/1000),
				"think":    fmt.Sprintf("%d", thinkTok),
				"gen":      fmt.Sprintf("%d", genTok),
			})
	}
	if err != nil {
		if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 && think.chars > 0 {
			msg.Content = "(interrupted while reasoning; the model's last thoughts:)\n..." + think.tail
		}
		if errors.Is(err, errStreamModel) {
			err = &ChatError{Kind: ErrKindModel, Retryable: false, Err: err}
		} else if errors.Is(err, errStreamMalformed) {
			err = &ChatError{Kind: ErrKindMalformed, Retryable: false, Err: err}
		} else {
			err = &ChatError{Kind: ErrKindStream, Retryable: true, Err: err}
		}
		return msg, finish, err
	}
	if finish == "length" {
		emitLine("\n  (response truncated at the generation cap — reasoning models can spend the whole budget thinking; see max_tokens in config)")
	}
	// Reasoning models sometimes put their entire answer in the reasoning
	// stream and emit nothing else. An empty reply would end the turn in
	// silence; surface the thinking tail so the user (and the transcript)
	// see what the model concluded.
	if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 && think.chars > 0 {
		msg.Content = "(model produced only internal reasoning; its final thoughts:)\n..." + think.tail
	}
	return msg, finish, nil
}

func toolCallChars(m Message) int {
	n := 0
	for _, tc := range m.ToolCalls {
		n += len(tc.Function.Name) + len(tc.Function.Arguments)
	}
	return n
}

// parseSSE consumes an OpenAI-style server-sent-events stream, invoking
// onToken for each content fragment and assembling tool-call deltas
// (which arrive as indexed fragments) into complete ToolCalls.
// Instrumentation callbacks are supplied per request through
// parseSSEWithCallbacks.

// streamCallbacks carries the per-request progress hooks for one SSE
// parse. These callbacks used to be package globals assigned at request
// start, so overlapping model calls could overwrite each other's spinner
// and TTFB hooks. Passing them through the parse keeps each request's
// instrumentation local to that request.
type streamCallbacks struct {
	onToolProgress func(name string, chars int)
	onReasoning    func(chars int)
	onFirstByte    func()
}

// reasoningStats carries what the model thought: total size, and the tail —
// kept because reasoning models sometimes put their entire ANSWER in the
// reasoning stream and emit no content at all (observed: a final assistant
// message with 0 chars and no tool calls after minutes of thinking).
type reasoningStats struct {
	chars int
	tail  string // last ~400 chars of reasoning
}

func parseSSE(r io.Reader, onToken func(string)) (Message, string, reasoningStats, error) {
	return parseSSEWithCallbacks(r, onToken, streamCallbacks{})
}

func parseSSEWithCallbacks(r io.Reader, onToken func(string), cb streamCallbacks) (Message, string, reasoningStats, error) {
	msg := Message{Role: "assistant"}
	var calls []ToolCall
	var think reasoningStats
	finish := ""
	malformed := 0
	toolArgBytes := 0
	var dataLines []string
	dataBytes := 0
	done := false

	// flush dispatches one complete SSE event. SSE events can contain
	// multiple data: lines; the spec joins them with newlines. Comment
	// lines (starting with ':') are ignored by the caller.
	flush := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		dataBytes = 0
		if strings.TrimSpace(payload) == "[DONE]" {
			done = true
			return nil
		}
		var c sseChunk
		if err := json.Unmarshal([]byte(payload), &c); err != nil {
			malformed++
			if malformed >= maxMalformedSSEFrames {
				return fmt.Errorf("%w: %d malformed data frames", errStreamMalformed, malformed)
			}
			return nil // tolerate isolated bad frames / unknown frames
		}
		malformed = 0
		return applySSEChunk(&c, &msg, &calls, &think, &finish, &toolArgBytes, onToken, &cb)
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for !done && sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return msg, finish, think, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value := line, ""
		if i := strings.IndexByte(line, ':'); i >= 0 {
			field, value = line[:i], line[i+1:]
			value = strings.TrimPrefix(value, " ")
		}
		if field != "data" {
			continue
		}
		// Some OpenAI-compatible servers omit the blank line between events.
		// Dispatch a complete chunk immediately so tokens keep streaming and a
		// bad line before it cannot take it down too.
		standalone := isStandaloneSSEData(value)
		if standalone {
			if err := flush(); err != nil {
				return msg, finish, think, err
			}
			if done {
				break
			}
		}
		dataBytes += len(value) + 1 // + newline restored by Join
		if dataBytes > maxSSEEventBytes {
			return msg, finish, think, fmt.Errorf("%w: data event exceeds %d bytes", errStreamMalformed, maxSSEEventBytes)
		}
		dataLines = append(dataLines, value)
		if standalone {
			if err := flush(); err != nil {
				return msg, finish, think, err
			}
		}
	}
	if !done {
		// The SSE spec dispatches a final event even without a trailing
		// blank line. Dropping it would lose the last chunk on a truncated
		// keep-alive connection.
		if err := flush(); err != nil {
			return msg, finish, think, err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return msg, finish, think, fmt.Errorf("%w: line exceeds %d bytes", errStreamMalformed, 4*1024*1024)
		}
		return msg, finish, think, err
	}
	if len(calls) > 0 {
		msg.ToolCalls = calls
	}
	return msg, finish, think, nil
}

type sseDeltaToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string             `json:"content"`
			ReasoningContent string             `json:"reasoning_content"`
			Reasoning        string             `json:"reasoning"`
			ToolCalls        []sseDeltaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// isStandaloneSSEData reports whether one data: line is a whole event by
// itself. A fragment of a multi-line event has neither choices nor error.
func isStandaloneSSEData(value string) bool {
	if strings.TrimSpace(value) == "[DONE]" {
		return true
	}
	var c sseChunk
	return json.Unmarshal([]byte(value), &c) == nil && (c.Choices != nil || c.Error != nil)
}

// mergeSSEName appends streamed name fragments. Servers differ: some send
// one fragment, some send cumulative prefixes, and some repeat the full
// name on every delta. Handle all three without duplicating the name.
func mergeSSEName(dst, frag string) string {
	if frag == "" {
		return dst
	}
	if dst == "" || strings.HasPrefix(frag, dst) && len(frag) > len(dst) {
		return frag
	}
	if frag == dst {
		return dst
	}
	return dst + frag
}

// applySSEChunk merges one decoded event into the response. Tool-call
// indexes are validated before use: a negative index used to panic outside
// the tool recovery boundary, and a large index grew the slice without bound.
func applySSEChunk(c *sseChunk, msg *Message, calls *[]ToolCall, think *reasoningStats, finish *string, toolArgBytes *int, onToken func(string), cb *streamCallbacks) error {
	if c.Error != nil {
		return fmt.Errorf("%w: %s", errStreamModel, c.Error.Message)
	}
	if len(c.Choices) == 0 {
		return nil
	}
	// We request one completion, so the first choice is the response. Do
	// not merge choices: their indexes belong to separate completions.
	ch := c.Choices[0]
	if ch.Delta.Content != "" || ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" || len(ch.Delta.ToolCalls) > 0 {
		if cb.onFirstByte != nil {
			cb.onFirstByte()
			cb.onFirstByte = nil // once per parse
		}
	}
	if rc := ch.Delta.ReasoningContent + ch.Delta.Reasoning; rc != "" {
		think.chars += len(rc)
		think.tail += rc
		if len(think.tail) > 400 {
			think.tail = think.tail[len(think.tail)-400:]
		}
		if cb.onReasoning != nil {
			cb.onReasoning(think.chars)
		}
	}
	if ch.Delta.Content != "" {
		msg.Content += ch.Delta.Content
		if onToken != nil {
			onToken(ch.Delta.Content)
		}
	}
	for _, d := range ch.Delta.ToolCalls {
		if d.Index < 0 || d.Index >= maxSSEToolCalls {
			return fmt.Errorf("%w: tool-call index %d outside 0..%d", errStreamMalformed, d.Index, maxSSEToolCalls-1)
		}
		for len(*calls) <= d.Index {
			*calls = append(*calls, ToolCall{Type: "function"})
		}
		tc := &(*calls)[d.Index]
		if d.ID != "" {
			tc.ID = d.ID
		}
		if d.Type != "" {
			tc.Type = d.Type
		}
		if d.Function.Name != "" {
			tc.Function.Name = mergeSSEName(tc.Function.Name, d.Function.Name)
			if len(tc.Function.Name) > 1024 {
				return fmt.Errorf("%w: tool-call name exceeds %d bytes", errStreamMalformed, 1024)
			}
		}
		if len(d.Function.Arguments) > 0 {
			if len(tc.Function.Arguments)+len(d.Function.Arguments) > maxSSEToolCallArgs {
				return fmt.Errorf("%w: tool call %d arguments exceed %d bytes", errStreamMalformed, d.Index, maxSSEToolCallArgs)
			}
			*toolArgBytes += len(d.Function.Arguments)
			if *toolArgBytes > maxSSEToolCallArgsAll {
				return fmt.Errorf("%w: total tool-call arguments exceed %d bytes", errStreamMalformed, maxSSEToolCallArgsAll)
			}
			tc.Function.Arguments += d.Function.Arguments
		}
		if cb.onToolProgress != nil {
			cb.onToolProgress(tc.Function.Name, len(tc.Function.Arguments))
		}
	}
	if ch.FinishReason != "" {
		*finish = ch.FinishReason
	}
	return nil
}

// firstModel asks GET /v1/models and returns the first chat-capable model,
// skipping embedding models (LM Studio always lists its built-in embedder).
// firstModel asks the server for its model list and picks the first one
// that doesn't look like an embedding model — the sane default when no
// -model flag or config entry names one.
func firstModel(baseURL string) (string, error) {
	resp, err := getWithAuth(baseURL + "/v1/models")
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Data) == 0 {
		return "", fmt.Errorf("server reports no models loaded")
	}
	for _, m := range out.Data {
		if !strings.Contains(strings.ToLower(m.ID), "embed") {
			return m.ID, nil
		}
	}
	return "", fmt.Errorf("only embedding models loaded — load a chat model in LM Studio")
}

// getWithAuth issues a GET with the Bearer header attached when configured,
// so model discovery works against authenticated endpoints too.
func getWithAuth(url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	setAuth(req)
	return httpClient.Do(req)
}

// listModels returns every model id the server offers (for /model).
func listModels(baseURL string) ([]string, error) {
	resp, err := getWithAuth(baseURL + "/v1/models")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		if !strings.Contains(strings.ToLower(m.ID), "embed") {
			ids = append(ids, m.ID)
		}
	}
	return ids, nil
}

// firstSentence trims a tool description to its first sentence for /tools.
// firstSentence trims a tool description for the /tools listing.
func firstSentence(s string) string {
	if i := strings.IndexByte(s, '.'); i != -1 {
		return s[:i+1]
	}
	return s
}
