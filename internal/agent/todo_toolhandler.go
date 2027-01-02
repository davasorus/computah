package agent

import (
	"context"

	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxTodoOperations keeps session-owned todo storage and terminal
// rendering in the agent. The handler owns payload validation and update
// coordination.
type sandboxTodoOperations struct{}

func (sandboxTodoOperations) ReplaceTodos(ctx context.Context, items []toolhandler.TodoItem) {
	converted := make([]todoItem, len(items))
	for i, item := range items {
		converted[i] = todoItem{Text: item.Text, Done: item.Done}
	}
	setTodosForSession(SessionFromContext(ctx), converted)
}

func (sandboxTodoOperations) RenderTodos(ctx context.Context) {
	renderTodosForSession(SessionFromContext(ctx))
}

func toolUpdateTodos(a toolArgs) string {
	h := toolhandler.NewTodoHandler(sandboxTodoOperations{})
	return h.UpdateTodos(a, a["todos"])
}
