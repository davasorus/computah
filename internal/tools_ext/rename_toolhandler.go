package toolsext

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxRenameOperations keeps gopls discovery, path resolution, process
// execution, and the sandbox mutation transaction in the host.
type sandboxRenameOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxRenameOperations) Available() bool {
	return goplsAvailable()
}

func (o sandboxRenameOperations) Resolve(_ context.Context, path string) (string, error) {
	return o.sandbox.Resolve(path)
}

func (o sandboxRenameOperations) ReadFile(_ context.Context, path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (o sandboxRenameOperations) Rename(ctx context.Context, cmd toolhandler.RenameCommand) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	command := exec.CommandContext(cmdCtx, "gopls", "rename", "-d",
		fmt.Sprintf("%s:#%d", cmd.Path, cmd.Offset), cmd.NewName)
	command.Dir = o.sandbox.Root
	return command.CombinedOutput()
}

func (o sandboxRenameOperations) ApplyRenameDiff(_ context.Context, patch []byte) ([]string, error) {
	return o.sandbox.ApplyUnifiedDiff(patch)
}

func (o sandboxRenameOperations) RelativePaths(paths []string) []string {
	return core.RelPaths(o.sandbox.Root, paths)
}

type renamePresenter struct{}

func (renamePresenter) RenameSucceeded(symbol, newName string, files int) {
	_, _ = fmt.Fprintln(agent.EngineWriter(), core.Tint(core.ColorYellow,
		fmt.Sprintf("  ✏ RENAMED %s → %s (gopls, %d file(s))", core.LogSafe(symbol), core.LogSafe(newName), files)))
}

func toolRenameSymbol(s *agent.Sandbox, a agent.ToolArgs) string {
	req := toolhandler.RenameRequest{
		File:    a.Str("file"),
		Symbol:  a.Str("symbol"),
		NewName: a.Str("new_name"),
	}
	h := toolhandler.NewRenameHandler(sandboxRenameOperations{sandbox: s}, renamePresenter{})
	return h.RenameSymbol(a.Context(), req)
}

// findIdentOffset keeps the existing helper available to package tests while
// the stateless identifier lookup lives in toolhandler.
func findIdentOffset(src, ident string) int {
	return toolhandler.FindIdentOffset(src, ident)
}
