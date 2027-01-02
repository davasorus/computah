package toolhandler

import (
	"context"
	"encoding/json"
	"fmt"
)

// TodoItem is one visible checklist entry.
type TodoItem struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// TodoOperations are session-owned effects. The host owns todo storage and
// terminal rendering. The handler owns payload validation and update order.
type TodoOperations interface {
	ReplaceTodos(ctx context.Context, items []TodoItem)
	RenderTodos(ctx context.Context)
}

// TodoHandler coordinates one update_todos request. It has no session,
// runtime, approval, mutation, or presentation state.
type TodoHandler struct {
	ops TodoOperations
}

// NewTodoHandler returns a stateless checklist coordinator.
func NewTodoHandler(ops TodoOperations) TodoHandler {
	return TodoHandler{ops: ops}
}

// UpdateTodos decodes and validates the complete checklist, then delegates
// storage and rendering. An empty checklist clears stored state without a
// terminal render, matching the existing command behavior.
func (h TodoHandler) UpdateTodos(a Args, raw any) string {
	payload, err := json.Marshal(raw)
	if err != nil {
		return "ERROR: bad todos payload"
	}
	var items []TodoItem
	if err := json.Unmarshal(payload, &items); err != nil {
		return "ERROR: todos must be an array of {text, done}"
	}
	if len(items) == 0 {
		h.ops.ReplaceTodos(a.Context(), nil)
		return "OK: todo list cleared"
	}
	if len(items) > 20 {
		return "ERROR: keep the checklist to 20 items or fewer — group steps"
	}
	h.ops.ReplaceTodos(a.Context(), items)
	h.ops.RenderTodos(a.Context())
	done := 0
	for _, item := range items {
		if item.Done {
			done++
		}
	}
	return fmt.Sprintf("OK: checklist updated — %d/%d done", done, len(items))
}
