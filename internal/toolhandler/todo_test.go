package toolhandler

import (
	"context"
	"reflect"
	"testing"
)

type fakeTodoOperations struct {
	replaced    [][]TodoItem
	renderCalls int
	ctx         context.Context
}

// todoArgs allows context propagation tests without changing the shared
// fakeArgs contract used by the other handler tests.
type todoArgs struct {
	fakeArgs
	ctx context.Context
}

func (a todoArgs) Context() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (f *fakeTodoOperations) ReplaceTodos(ctx context.Context, items []TodoItem) {
	f.ctx = ctx
	f.replaced = append(f.replaced, append([]TodoItem(nil), items...))
}

func (f *fakeTodoOperations) RenderTodos(ctx context.Context) {
	f.ctx = ctx
	f.renderCalls++
}

func TestTodoHandlerUpdatesAndRenders(t *testing.T) {
	ops := &fakeTodoOperations{}
	h := NewTodoHandler(ops)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")
	a := todoArgs{
		fakeArgs: fakeArgs{"todos": []any{
			map[string]any{"text": "read", "done": true},
			map[string]any{"text": "fix"},
		}},
		ctx: ctx,
	}

	got := h.UpdateTodos(a, a.fakeArgs["todos"])
	want := "OK: checklist updated — 1/2 done"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	items := []TodoItem{{Text: "read", Done: true}, {Text: "fix"}}
	if !reflect.DeepEqual(ops.replaced, [][]TodoItem{items}) {
		t.Fatalf("replaced = %#v, want %#v", ops.replaced, items)
	}
	if ops.renderCalls != 1 {
		t.Fatalf("render calls = %d, want 1", ops.renderCalls)
	}
	if ops.ctx != ctx {
		t.Fatal("operation did not receive the turn context")
	}
}

func TestTodoHandlerClearsWithoutRendering(t *testing.T) {
	ops := &fakeTodoOperations{}
	h := NewTodoHandler(ops)

	if got := h.UpdateTodos(fakeArgs{"todos": []any{}}, []any{}); got != "OK: todo list cleared" {
		t.Fatalf("result = %q", got)
	}
	if len(ops.replaced) != 1 || ops.replaced[0] != nil {
		t.Fatalf("clear must replace with nil: %#v", ops.replaced)
	}
	if ops.renderCalls != 0 {
		t.Fatalf("clear must not render: %d calls", ops.renderCalls)
	}
}

func TestTodoHandlerRejectsInvalidPayload(t *testing.T) {
	ops := &fakeTodoOperations{}
	h := NewTodoHandler(ops)

	if got := h.UpdateTodos(fakeArgs{"todos": "not an array"}, "not an array"); got != "ERROR: todos must be an array of {text, done}" {
		t.Fatalf("bad payload result = %q", got)
	}
	items := make([]any, 21)
	for i := range items {
		items[i] = map[string]any{"text": "step"}
	}
	if got := h.UpdateTodos(fakeArgs{"todos": items}, items); got != "ERROR: keep the checklist to 20 items or fewer — group steps" {
		t.Fatalf("oversize result = %q", got)
	}
	if len(ops.replaced) != 0 || ops.renderCalls != 0 {
		t.Fatal("rejected payloads must have no effects")
	}
}

func TestTodoHandlerMarshalFailure(t *testing.T) {
	ops := &fakeTodoOperations{}
	h := NewTodoHandler(ops)

	got := h.UpdateTodos(fakeArgs{"todos": make(chan int)}, make(chan int))
	if got != "ERROR: bad todos payload" {
		t.Fatalf("result = %q", got)
	}
	if len(ops.replaced) != 0 || ops.renderCalls != 0 {
		t.Fatal("marshal failure must have no effects")
	}
}

func TestTodoHandlerUsesBackgroundContextByDefault(t *testing.T) {
	ops := &fakeTodoOperations{}
	h := NewTodoHandler(ops)

	_ = h.UpdateTodos(fakeArgs{"todos": []any{map[string]any{"text": "step"}}}, []any{map[string]any{"text": "step"}})
	if ops.ctx == nil {
		t.Fatal("context must not be nil")
	}
}
