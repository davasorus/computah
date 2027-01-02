package toolsext

import (
	"context"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxTestOperations keeps command authorization, process execution, and
// environment handling in the host.
type sandboxTestOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxTestOperations) Authorize(ctx context.Context, display string) string {
	return o.sandbox.AuthorizeCommandContext(ctx, display)
}

func (o sandboxTestOperations) Run(ctx context.Context, pattern string) toolhandler.TestRunResult {
	out, code, err := agent.ExecArgvContext(ctx, o.sandbox.Root, "go", "test", pattern)
	return toolhandler.TestRunResult{Output: out, Code: code, Err: err}
}

func (sandboxTestOperations) ParseFailures(output string) string {
	return core.ParseTestFailures(output)
}

func (sandboxTestOperations) Tail(output string, limit int) string {
	return agent.Tail(output, limit)
}

func toolRunTests(s *agent.Sandbox, a agent.ToolArgs) string {
	h := toolhandler.NewTestHandler(sandboxTestOperations{sandbox: s})
	return h.RunTests(a.Context(), a.Str("path"))
}

// testPatternArg and testPattern keep the existing helpers available to
// package tests while stateless path handling lives in toolhandler.
func testPatternArg(path string) (string, error) {
	return toolhandler.TestPatternArg(path)
}

func testPattern(path string) string {
	return toolhandler.TestPattern(path)
}
