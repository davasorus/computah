package toolsext

import (
	"context"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxGitOperations keeps workspace path confinement and the hardened Git
// read implementation in the host.
type sandboxGitOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxGitOperations) ResolvePath(_ context.Context, path string) (string, error) {
	return core.ConfinePath(o.sandbox.Root, path)
}

func (o sandboxGitOperations) Log(ctx context.Context, path string, count int) toolhandler.GitResult {
	return gitResult(gitReader.Log(ctx, o.sandbox.Root, path, count))
}

func (o sandboxGitOperations) Blame(ctx context.Context, path string, start, end int) toolhandler.GitResult {
	return gitResult(gitReader.Blame(ctx, o.sandbox.Root, path, start, end))
}

func (o sandboxGitOperations) Show(ctx context.Context, ref string) toolhandler.GitResult {
	return gitResult(gitReader.Show(ctx, o.sandbox.Root, ref))
}

func gitResult(out string, code int, err error) toolhandler.GitResult {
	return toolhandler.GitResult{Output: out, Code: code, Err: err}
}

func toolGitLog(s *agent.Sandbox, a agent.ToolArgs) string {
	h := toolhandler.NewGitHandler(sandboxGitOperations{sandbox: s})
	return h.Log(a)
}

func toolGitBlame(s *agent.Sandbox, a agent.ToolArgs) string {
	h := toolhandler.NewGitHandler(sandboxGitOperations{sandbox: s})
	return h.Blame(a)
}

func toolGitShow(s *agent.Sandbox, a agent.ToolArgs) string {
	h := toolhandler.NewGitHandler(sandboxGitOperations{sandbox: s})
	return h.Show(a)
}
