// Package llm owns the OpenAI-compatible model transport.
//
// It builds chat and embedding requests, sends authenticated HTTP calls,
// classifies failures, and parses streaming responses. It has no dependency
// on the agent runtime, tool registry, sessions, or frontend events.
package llm

import (
	"encoding/json"

	"github.com/davasorus/computah/internal/core"
)

// Message and ToolCall are the shared conversation types. Message.Origin is
// local metadata and is removed before a request leaves the process.
type Message = core.Message
type ToolCall = core.ToolCall

// Request is one OpenAI-compatible chat completion request.
type Request struct {
	Model           string           `json:"model"`
	Messages        []Message        `json:"messages"`
	Tools           []map[string]any `json:"tools,omitempty"`
	Stream          bool             `json:"stream"`
	MaxTokens       int              `json:"max_tokens,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"`
}

// Result is the assembled model response and local timing metadata.
type Result struct {
	Message   Message
	Finish    string
	Reasoning ReasoningStats
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type wireRequest struct {
	Model           string           `json:"model"`
	Messages        []wireMessage    `json:"messages"`
	Tools           []map[string]any `json:"tools,omitempty"`
	Stream          bool             `json:"stream"`
	MaxTokens       int              `json:"max_tokens,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"`
}

// MarshalJSON strips local origin metadata before sending the request. This
// keeps persistence metadata out of the model server's wire format.
func (r Request) MarshalJSON() ([]byte, error) {
	messages := make([]wireMessage, len(r.Messages))
	for i, m := range r.Messages {
		messages[i] = wireMessage{
			Role:       m.Role,
			Content:    m.Content,
			ToolCalls:  m.ToolCalls,
			ToolCallID: m.ToolCallID,
		}
	}
	return json.Marshal(wireRequest{
		Model:           r.Model,
		Messages:        messages,
		Tools:           r.Tools,
		Stream:          r.Stream,
		MaxTokens:       r.MaxTokens,
		ReasoningEffort: r.ReasoningEffort,
	})
}
