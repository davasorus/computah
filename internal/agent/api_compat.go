package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/llm"
)

// ---------- OpenAI-compatible API compatibility surface ----------

type ChatRequest = llm.Request
type ChatErrorKind = llm.ChatErrorKind

const (
	ErrKindUnknown    = llm.ErrKindUnknown
	ErrKindEncode     = llm.ErrKindEncode
	ErrKindConnection = llm.ErrKindConnection
	ErrKindTimeout    = llm.ErrKindTimeout
	ErrKindClient     = llm.ErrKindClient
	ErrKindRateLimit  = llm.ErrKindRateLimit
	ErrKindServer     = llm.ErrKindServer
	ErrKindStream     = llm.ErrKindStream
	ErrKindModel      = llm.ErrKindModel
	ErrKindMalformed  = llm.ErrKindMalformed
)

type ChatError = llm.ChatError

type reasoningStats struct {
	chars int
	tail  string
}

type streamCallbacks struct {
	onToolProgress func(name string, chars int)
	onReasoning    func(chars int)
	onFirstByte    func()
}

func reasoningStatsFromLLM(s llm.ReasoningStats) reasoningStats {
	return reasoningStats{chars: s.Chars, tail: s.Tail}
}

func (cb streamCallbacks) exported() llm.StreamCallbacks {
	return llm.StreamCallbacks{
		OnToolProgress: cb.onToolProgress,
		OnReasoning:    cb.onReasoning,
		OnFirstByte:    cb.onFirstByte,
	}
}

var errStreamMalformed = llm.ErrStreamMalformed

const (
	maxSSEToolCalls       = llm.MaxSSEToolCalls
	maxSSEToolCallArgs    = llm.MaxSSEToolCallArgs
	maxSSEToolCallArgsAll = llm.MaxSSEToolCallArgsAll
)

// reasoningEffort / planReasoningEffort control the model's thinking budget
// per request. Plan mode gets its own setting because deep thinking earns its
// time there. Empty omits the parameter.
var (
	reasoningEffort     string
	planReasoningEffort string
)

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
var maxGenTokens = 8192

// statsTrace prints a per-request timing line (enabled in eval mode).
var statsTrace bool

// apiKey is the compatibility credential used by the legacy runtime.
var apiKey string

// httpClient is the compatibility model client used by legacy APIs and
// out-of-package tool handlers.
var httpClient = llm.DefaultHTTPClient

func retryable(err error) bool { return llm.Retryable(err) }

func toolDef(name, desc string, props map[string]any, required []string) map[string]any {
	if required == nil {
		required = []string{}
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

func setAuth(req *http.Request) {
	setAuthForRuntime(req, DefaultRuntime())
}

func setAuthForRuntime(req *http.Request, rt *Runtime) {
	key := ""
	if rt != nil {
		key = rt.APIKey()
	}
	llm.SetAuth(req, key)
}

func chat(ctx context.Context, baseURL, model string, messages []Message, onToken func(string)) (Message, string, error) {
	return chatWithCallbacks(ctx, baseURL, model, messages, onToken, streamCallbacks{}, turnPolicy{})
}

func chatWithCallbacks(ctx context.Context, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, error) {
	return chatWithCallbacksSession(ctx, RuntimeFromContext(ctx), SessionFromContext(ctx), baseURL, model, messages, onToken, cb, policy)
}

func chatWithCallbacksSession(ctx context.Context, rt *Runtime, session *Session, baseURL, model string, messages []Message, onToken func(string), cb streamCallbacks, policy turnPolicy) (Message, string, error) {
	ctx = withSessionContext(ctx, rt, session)
	start := time.Now()
	firstByte := time.Time{}
	promptTok := estimateTokens(messages)

	key := ""
	if rt != nil {
		key = rt.APIKey()
	}
	client := &llm.Client{BaseURL: baseURL, APIKey: key, HTTPClient: httpClient}
	result, err := client.Chat(ctx, llm.Request{
		Model:           model,
		Messages:        messages,
		Tools:           rt.ToolRegistry().currentTools(policy),
		Stream:          true,
		MaxTokens:       maxGenTokens,
		ReasoningEffort: currentReasoningEffortForRuntime(rt, policy),
	}, onToken, llm.StreamCallbacks{
		OnToolProgress: cb.onToolProgress,
		OnReasoning:    cb.onReasoning,
		OnFirstByte: func() {
			firstByte = time.Now()
			if cb.onFirstByte != nil {
				cb.onFirstByte()
			}
		},
	})

	// Record throughput even on error/interrupt. TTFB defaults to total when
	// no byte ever arrived.
	end := time.Now()
	if firstByte.IsZero() {
		firstByte = end
	}
	genTok := (len(result.Message.Content) + toolCallChars(result.Message)) / 4
	thinkTok := result.Reasoning.Chars / 4
	session.stats.record(promptTok, genTok, thinkTok, firstByte.Sub(start), end.Sub(start))
	if statsTrace {
		emitStats(fmt.Sprintf("    req: ~%dk prompt · ttfb %s · think %d tok · gen %d tok · total %s",
			promptTok/1000, firstByte.Sub(start).Round(100*time.Millisecond),
			thinkTok, genTok, end.Sub(start).Round(100*time.Millisecond)),
			map[string]string{
				"prompt_k": fmt.Sprintf("%d", promptTok/1000),
				"think":    fmt.Sprintf("%d", thinkTok),
				"gen":      fmt.Sprintf("%d", genTok),
			})
	}
	if err == nil && result.Finish == "length" {
		emitLine("\n  (response truncated at the generation cap — reasoning models can spend the whole budget thinking; see max_tokens in config)")
	}
	if err == nil && strings.TrimSpace(result.Message.Content) == "" && len(result.Message.ToolCalls) == 0 && result.Reasoning.Chars > 0 {
		result.Message.Content = "(model produced only internal reasoning; its final thoughts:)\n..." + result.Reasoning.Tail
	}
	return result.Message, result.Finish, err
}

func toolCallChars(m Message) int {
	n := 0
	for _, tc := range m.ToolCalls {
		n += len(tc.Function.Name) + len(tc.Function.Arguments)
	}
	return n
}

// parseSSE consumes an OpenAI-style server-sent-events stream.
func parseSSE(r io.Reader, onToken func(string)) (Message, string, reasoningStats, error) {
	return parseSSEWithCallbacks(r, onToken, streamCallbacks{})
}

// parseSSEWithCallbacks is the compatibility entry point for the llm parser.
func parseSSEWithCallbacks(r io.Reader, onToken func(string), cb streamCallbacks) (Message, string, reasoningStats, error) {
	msg, finish, think, err := llm.ParseSSEWithCallbacks(r, onToken, cb.exported())
	return msg, finish, reasoningStatsFromLLM(think), err
}

func mergeSSEName(dst, frag string) string { return llm.MergeSSEName(dst, frag) }

// wireMessages strips local-only metadata before a request leaves the process.
func wireMessages(messages []Message) []wireMessage {
	out := make([]wireMessage, len(messages))
	for i, m := range messages {
		out[i] = wireMessage{Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
	}
	return out
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// firstModel asks GET /v1/models and returns the first chat-capable model.
func firstModel(baseURL string) (string, error) {
	return llm.NewClient(baseURL, runtimeAPIKey()).FirstModel()
}

// listModels returns every model id the server offers (for /model).
func listModels(baseURL string) ([]string, error) {
	return llm.NewClient(baseURL, runtimeAPIKey()).ListModels()
}
