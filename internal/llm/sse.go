package llm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

var (
	// ErrStreamModel marks a mid-stream error reported by the model server.
	ErrStreamModel = errors.New("model/server stream error")
	// ErrStreamMalformed marks too many malformed frames in one SSE stream.
	ErrStreamMalformed = errors.New("malformed SSE stream")
)

const (
	MaxMalformedSSEFrames = 3
	MaxSSEToolCalls       = 64
	MaxSSEToolCallArgs    = 256 << 10
	MaxSSEToolCallArgsAll = 1 << 20
	MaxSSEEventBytes      = 8 << 20
)

// StreamCallbacks carries per-request progress hooks. The parser clears
// OnFirstByte after the first delta.
type StreamCallbacks struct {
	OnToolProgress func(name string, chars int)
	OnReasoning    func(chars int)
	OnFirstByte    func()
}

// ReasoningStats carries the amount and tail of model reasoning.
type ReasoningStats struct {
	Chars int
	Tail  string
}

// ParseSSE consumes an OpenAI-style event stream and assembles content and
// tool-call fragments.
func ParseSSE(r io.Reader, onToken func(string)) (Message, string, ReasoningStats, error) {
	return ParseSSEWithCallbacks(r, onToken, StreamCallbacks{})
}

// ParseSSEWithCallbacks consumes an event stream with request-local hooks.
func ParseSSEWithCallbacks(r io.Reader, onToken func(string), cb StreamCallbacks) (Message, string, ReasoningStats, error) {
	msg := Message{Role: "assistant"}
	var calls []ToolCall
	var think ReasoningStats
	finish := ""
	malformed := 0
	toolArgBytes := 0
	var dataLines []string
	dataBytes := 0
	done := false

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
			if malformed >= MaxMalformedSSEFrames {
				return fmt.Errorf("%w: %d malformed data frames", ErrStreamMalformed, malformed)
			}
			return nil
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
		standalone := isStandaloneSSEData(value)
		if standalone {
			if err := flush(); err != nil {
				return msg, finish, think, err
			}
			if done {
				break
			}
		}
		dataBytes += len(value) + 1
		if dataBytes > MaxSSEEventBytes {
			return msg, finish, think, fmt.Errorf("%w: data event exceeds %d bytes", ErrStreamMalformed, MaxSSEEventBytes)
		}
		dataLines = append(dataLines, value)
		if standalone {
			if err := flush(); err != nil {
				return msg, finish, think, err
			}
		}
	}
	if !done {
		if err := flush(); err != nil {
			return msg, finish, think, err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return msg, finish, think, fmt.Errorf("%w: line exceeds %d bytes", ErrStreamMalformed, 4*1024*1024)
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

func isStandaloneSSEData(value string) bool {
	if strings.TrimSpace(value) == "[DONE]" {
		return true
	}
	var c sseChunk
	return json.Unmarshal([]byte(value), &c) == nil && (c.Choices != nil || c.Error != nil)
}

// MergeSSEName handles fragmented, cumulative, and repeated tool names.
func MergeSSEName(dst, frag string) string {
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

func applySSEChunk(c *sseChunk, msg *Message, calls *[]ToolCall, think *ReasoningStats, finish *string, toolArgBytes *int, onToken func(string), cb *StreamCallbacks) error {
	if c.Error != nil {
		return fmt.Errorf("%w: %s", ErrStreamModel, c.Error.Message)
	}
	if len(c.Choices) == 0 {
		return nil
	}
	ch := c.Choices[0]
	if ch.Delta.Content != "" || ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" || len(ch.Delta.ToolCalls) > 0 {
		if cb.OnFirstByte != nil {
			cb.OnFirstByte()
			cb.OnFirstByte = nil
		}
	}
	if rc := ch.Delta.ReasoningContent + ch.Delta.Reasoning; rc != "" {
		think.Chars += len(rc)
		think.Tail += rc
		if len(think.Tail) > 400 {
			think.Tail = think.Tail[len(think.Tail)-400:]
		}
		if cb.OnReasoning != nil {
			cb.OnReasoning(think.Chars)
		}
	}
	if ch.Delta.Content != "" {
		msg.Content += ch.Delta.Content
		if onToken != nil {
			onToken(ch.Delta.Content)
		}
	}
	for _, d := range ch.Delta.ToolCalls {
		if d.Index < 0 || d.Index >= MaxSSEToolCalls {
			return fmt.Errorf("%w: tool-call index %d outside 0..%d", ErrStreamMalformed, d.Index, MaxSSEToolCalls-1)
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
			tc.Function.Name = MergeSSEName(tc.Function.Name, d.Function.Name)
			if len(tc.Function.Name) > 1024 {
				return fmt.Errorf("%w: tool-call name exceeds %d bytes", ErrStreamMalformed, 1024)
			}
		}
		if len(d.Function.Arguments) > 0 {
			if len(tc.Function.Arguments)+len(d.Function.Arguments) > MaxSSEToolCallArgs {
				return fmt.Errorf("%w: tool call %d arguments exceed %d bytes", ErrStreamMalformed, d.Index, MaxSSEToolCallArgs)
			}
			*toolArgBytes += len(d.Function.Arguments)
			if *toolArgBytes > MaxSSEToolCallArgsAll {
				return fmt.Errorf("%w: total tool-call arguments exceed %d bytes", ErrStreamMalformed, MaxSSEToolCallArgsAll)
			}
			tc.Function.Arguments += d.Function.Arguments
		}
		if cb.OnToolProgress != nil {
			cb.OnToolProgress(tc.Function.Name, len(tc.Function.Arguments))
		}
	}
	if ch.FinishReason != "" {
		*finish = ch.FinishReason
	}
	return nil
}
