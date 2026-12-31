package agent

import "github.com/davasorus/computah/internal/toolrender"

// summarizeToolResult produces a one-line result for display in the
// transcript. The model still receives the full result; this is solely for
// the user-facing event stream. Tools that already print their own trace
// (writes, edits, shell, fetches, subtasks) stay quiet on success so the
// transcript does not duplicate the same action.
func summarizeToolResult(tool, result string) string {
	return toolrender.Result(tool, result)
}
