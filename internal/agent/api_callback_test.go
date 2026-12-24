package agent

import (
	"strings"
	"testing"
)

// Callbacks are request-local. A slow stream must not observe, or be
// observed through, hooks installed by an overlapping request.
func TestStreamCallbacksAreRequestLocal(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"

	var first, second reasoningStats
	var firstTokens, secondTokens strings.Builder
	var firstReasoning, secondReasoning int

	cb1 := streamCallbacks{
		onReasoning: func(chars int) { firstReasoning = chars },
	}
	cb2 := streamCallbacks{
		onReasoning: func(chars int) { secondReasoning = chars },
	}

	msg1, finish1, think1, err := parseSSEWithCallbacks(strings.NewReader(stream), func(s string) { firstTokens.WriteString(s) }, cb1)
	if err != nil {
		t.Fatal(err)
	}
	msg2, finish2, think2, err := parseSSEWithCallbacks(strings.NewReader(stream), func(s string) { secondTokens.WriteString(s) }, cb2)
	if err != nil {
		t.Fatal(err)
	}
	first, second = think1, think2

	if msg1.Content != "answer" || msg2.Content != "answer" || firstTokens.String() != "answer" || secondTokens.String() != "answer" {
		t.Fatalf("content callbacks crossed: %q %q %q %q", msg1.Content, msg2.Content, firstTokens.String(), secondTokens.String())
	}
	if finish1 != "stop" || finish2 != "stop" {
		t.Fatalf("finish reasons = %q, %q", finish1, finish2)
	}
	if first.chars == 0 || second.chars == 0 || firstReasoning == 0 || secondReasoning == 0 {
		t.Fatalf("reasoning callbacks did not fire: %+v %+v %d %d", first, second, firstReasoning, secondReasoning)
	}
	if firstReasoning != secondReasoning || firstReasoning != len("think") {
		t.Fatalf("reasoning callbacks crossed: first=%d second=%d", firstReasoning, secondReasoning)
	}
}
