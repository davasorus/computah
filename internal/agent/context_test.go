package agent

import (
	"fmt"
	"strings"
	"testing"
)

func mkConvo() []Message {
	msgs := []Message{{Role: "system", Content: "SYSPROMPT"}}
	msgs = append(msgs, Message{Role: "user", Content: "refactor proj9 to dependency injection"}) // the goal
	// A middle turn full of tool traffic that must all be elided.
	call := Message{Role: "assistant"}
	call.ToolCalls = []ToolCall{{ID: "1"}}
	call.ToolCalls[0].Function.Name = "read_file"
	call.ToolCalls[0].Function.Arguments = `{"path":"db.go"}`
	msgs = append(msgs, call,
		Message{Role: "tool", ToolCallID: "1", Content: "huge stale file content " + strings.Repeat("x", 5000)},
		Message{Role: "assistant", Content: "I refactored the Database package."},
		Message{Role: "user", Content: "[The user interrupted this turn.]"}, // synthetic: elided
	)
	for i := 0; i < 15; i++ {
		msgs = append(msgs,
			Message{Role: "user", Content: "intermediate question " + strings.Repeat("q", 400)},
			Message{Role: "assistant", Content: "intermediate answer " + strings.Repeat("a", 400)},
		)
	}
	msgs = append(msgs, Message{Role: "user", Content: "now fix the repository mapping"})
	return msgs
}

func TestDistillInvariants(t *testing.T) {
	sb := &Sandbox{Root: t.TempDir()}
	sb.RecordMutation("todo/repository.go", "todo/repository.go", "Database/db.go")
	oldTodos := currentTodos()
	setTodos([]todoItem{{Text: "map ListItems", Done: true}, {Text: "map SaveItems"}})
	defer setTodos(oldTodos)

	wire := distill(mkConvo(), sb)

	if wire[0].Content != "SYSPROMPT" {
		t.Fatal("system prompt must lead")
	}
	for _, m := range wire {
		if m.Role == "tool" {
			t.Fatal("wire must contain no tool results")
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			t.Fatal("wire must contain no tool-calling assistant messages")
		}
		if strings.Contains(m.Content, "stale file content") {
			t.Fatal("stale tool output leaked into the wire")
		}
	}
	last := wire[len(wire)-1]
	if last.Role != "user" || last.Content != "now fix the repository mapping" {
		t.Fatalf("newest instruction must be last: %+v", last)
	}
	joined := ""
	for _, m := range wire {
		joined += m.Content + "\n"
	}
	if !strings.Contains(joined, "dependency injection") {
		t.Fatal("session goal must survive the window sliding past it")
	}
	if !strings.Contains(joined, "[Session state]") || !strings.Contains(joined, "todo/repository.go, Database/db.go") {
		t.Fatal("state block must list deduped modified files")
	}
	if !strings.Contains(joined, "[x] map ListItems") || !strings.Contains(joined, "[ ] map SaveItems") {
		t.Fatal("checklist must be in the state block")
	}
	if !strings.Contains(joined, "re-read files") {
		t.Fatal("elision note missing")
	}
	if strings.Contains(joined, "interrupted this turn") {
		t.Fatal("synthetic [bracket] user messages must be elided")
	}
	if estimateTokens(wire) > distillBudget+2500 { // budget + system/state overhead
		t.Fatalf("wire too large: ~%d tokens", estimateTokens(wire))
	}
	if estimateTokens(wire) >= estimateTokens(mkConvo()) {
		t.Fatal("distilled wire must be smaller than the canonical transcript")
	}
}

func TestDistillMovesStateIntoVolatileSuffix(t *testing.T) {
	oldTodos := currentTodos()
	setTodos([]todoItem{{Text: "keep it stable"}})
	defer setTodos(oldTodos)
	sb := &Sandbox{Root: t.TempDir()}
	sb.RecordMutation("context.go")
	msgs := []Message{
		{Role: "system", Content: "sys", Origin: OriginSystem},
		{Role: "user", Content: "first instruction", Origin: OriginUser},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "second instruction", Origin: OriginUser},
	}
	wire := distill(msgs, sb)
	if len(wire) != 5 {
		t.Fatalf("wire length = %d, want 5: %+v", len(wire), wire)
	}
	if wire[0].Content != "sys" || wire[1].Content != "first instruction" || wire[2].Content != "first answer" {
		t.Fatalf("stable prefix changed: %+v", wire)
	}
	if !strings.HasPrefix(wire[3].Content, "[Session state]") || wire[4].Content != "second instruction" {
		t.Fatalf("state or live instruction is in the wrong position: %+v", wire)
	}
}

func TestDistillOmitsStateOnFirstTurnWithoutMetadata(t *testing.T) {
	oldTodos := currentTodos()
	setTodos(nil)
	defer setTodos(oldTodos)
	msgs := []Message{
		{Role: "system", Content: "sys", Origin: OriginSystem},
		{Role: "user", Content: "hello", Origin: OriginUser},
	}
	wire := distill(msgs, &Sandbox{Root: t.TempDir()})
	if len(wire) != 2 {
		t.Fatalf("first-turn state expanded a small request: %+v", wire)
	}
	if estimateTokens(wire) > estimateTokens(msgs) {
		t.Fatalf("first-turn wire is larger than canonical: %d > %d", estimateTokens(wire), estimateTokens(msgs))
	}
}

func TestDistillTrimUsesQuantizedPrefix(t *testing.T) {
	oldWindow, oldBudget := contextV2Window, distillBudget
	contextV2Window, distillBudget = 10, 100000
	defer func() { contextV2Window, distillBudget = oldWindow, oldBudget }()

	dialogue := []Message{}
	for i := 0; i < 16; i++ {
		dialogue = append(dialogue,
			Message{Role: "user", Content: fmt.Sprintf("question %d", i)},
			Message{Role: "assistant", Content: fmt.Sprintf("answer %d", i)},
		)
	}
	window := trimDialogueWindow(dialogue)
	if len(window) >= len(dialogue) {
		t.Fatalf("window did not trim: %d messages", len(window))
	}
	for i := 0; i < 5; i++ {
		dialogue = append(dialogue,
			Message{Role: "user", Content: fmt.Sprintf("question %d", 16+i)},
			Message{Role: "assistant", Content: fmt.Sprintf("answer %d", 16+i)},
		)
		next := trimDialogueWindow(dialogue)
		if i < 2 && next[0].Content != window[0].Content {
			t.Fatalf("trim boundary moved within a block on turn %d: before=%q after=%q", i+1, window[0].Content, next[0].Content)
		}
		if i >= 2 && next[0].Content == window[0].Content {
			t.Fatalf("trim boundary did not advance after a block on turn %d", i+1)
		}
	}
}

func TestDistillTrimmedWirePreservesStablePrefixWhenStateChanges(t *testing.T) {
	oldWindow, oldBudget := contextV2Window, distillBudget
	oldTodos := currentTodos()
	contextV2Window, distillBudget = 10, 100000
	setTodos([]todoItem{{Text: "keep it stable"}})
	defer func() {
		contextV2Window, distillBudget = oldWindow, oldBudget
		setTodos(oldTodos)
	}()

	sb := &Sandbox{Root: t.TempDir()}
	sb.RecordMutation("a.go")
	msgs := []Message{{Role: "system", Content: "sys", Origin: OriginSystem}}
	for i := 0; i < 16; i++ {
		msgs = append(msgs,
			Message{Role: "user", Content: fmt.Sprintf("question %d", i), Origin: OriginUser},
			Message{Role: "assistant", Content: fmt.Sprintf("answer %d", i)},
		)
	}
	before := distill(msgs, sb)
	sb.RecordMutation("b.go")
	setTodos([]todoItem{{Text: "keep it stable"}, {Text: "next step"}})
	after := distill(msgs, sb)

	prefixLen := 0
	for prefixLen < len(before) && prefixLen < len(after) &&
		before[prefixLen].Role == after[prefixLen].Role &&
		before[prefixLen].Content == after[prefixLen].Content {
		prefixLen++
	}
	// State is intentionally the only volatile message. The live user
	// instruction follows it, so every preceding dialogue message must match.
	stateIndex := prefixLen
	if stateIndex >= len(before) || !strings.HasPrefix(before[stateIndex].Content, "[Session state]") {
		t.Fatalf("first volatile message is not session state: common=%d before=%+v after=%+v", prefixLen, before, after)
	}
	if prefixLen != len(before)-3 {
		t.Fatalf("state changed the stable prefix: common=%d before=%d after=%d", prefixLen, len(before), len(after))
	}
	if before[stateIndex].Content == after[stateIndex].Content {
		t.Fatal("test setup did not change the state block")
	}
}

func TestDistillRespectsConfigOverrides(t *testing.T) {
	oldBudget, oldWindow := distillBudget, contextV2Window
	defer func() { distillBudget, contextV2Window = oldBudget, oldWindow }()

	// Tiny limits must be honored by the stable dialogue window. The newest
	// live instruction, goal line, and state block sit outside that window.
	distillBudget = 50
	contextV2Window = 2

	sb := &Sandbox{Root: t.TempDir()}
	wire := distill(mkConvo(), sb)

	recent := 0
	for _, m := range wire {
		if m.Role == "user" || m.Role == "assistant" {
			recent++
		}
	}
	if recent > contextV2Window+3 {
		t.Fatalf("distill did not respect overridden contextV2Window=%d: got %d dialogue messages", contextV2Window, recent)
	}
}

func TestDistillShortSessionPassthrough(t *testing.T) {
	msgs := []Message{{Role: "system", Content: "S"}, {Role: "user", Content: "hi"}}
	wire := distill(msgs, &Sandbox{Root: t.TempDir()})
	if wire[len(wire)-1].Content != "hi" {
		t.Fatal("short sessions must keep the instruction last")
	}
}

func TestDistillUsesTypedOrigins(t *testing.T) {
	sb := &Sandbox{Root: t.TempDir()}
	msgs := []Message{
		{Role: "system", Content: "S"},
		{Role: "user", Content: "real goal", Origin: OriginUser},
		{Role: "user", Content: "[Progress check — synthetic]", Origin: OriginHarness},
		{Role: "user", Content: "[verify] failed", Origin: OriginHarness},
		{Role: "user", Content: "real follow-up", Origin: OriginUser},
	}
	wire := distill(msgs, sb)
	joined := ""
	for _, m := range wire {
		joined += m.Content + "\n"
	}
	if strings.Contains(joined, "Progress check") || strings.Contains(joined, "[verify]") {
		t.Fatal("harness-origin messages leaked into distilled dialogue")
	}
	if !strings.Contains(joined, "real goal") || !strings.Contains(joined, "real follow-up") {
		t.Fatal("real user dialogue must survive")
	}
}
