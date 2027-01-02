package toolsext

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxBatchEditOperations keeps session mutation state, path policy, hook
// execution, and presentation in the agent. The handler owns validation and
// composition order.
type sandboxBatchEditOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxBatchEditOperations) ResolveEdit(_ context.Context, path string) (string, *toolhandler.BatchEditRejection) {
	if agent.IsProtected(path) {
		return "", &toolhandler.BatchEditRejection{Message: fmt.Sprintf("targets protected path %s", path)}
	}
	abs, err := o.sandbox.Resolve(path)
	if err != nil {
		return "", &toolhandler.BatchEditRejection{Message: err.Error()}
	}
	return abs, nil
}

func (o sandboxBatchEditOperations) ReadEditFile(_ context.Context, path string) ([]byte, *toolhandler.BatchEditRejection) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &toolhandler.BatchEditRejection{Message: err.Error()}
	}
	return data, nil
}

func (o sandboxBatchEditOperations) ApplyEdits(_ context.Context, files []toolhandler.EditFile) *toolhandler.BatchEditRejection {
	mutations := make([]agent.SandboxMutation, 0, len(files))
	for _, file := range files {
		mutations = append(mutations, agent.SandboxMutation{Path: file.Path, Data: file.Content})
	}
	if err := o.sandbox.ApplyMutations(mutations); err != nil {
		return &toolhandler.BatchEditRejection{Message: err.Error()}
	}
	return nil
}

func (o sandboxBatchEditOperations) RunPostEditHook(ctx context.Context, path string) (string, bool) {
	return agent.RunHookContext(ctx, "post_edit", map[string]string{"file": path})
}

func (o sandboxBatchEditOperations) RelativePaths(paths []string) []string {
	return core.RelPaths(o.sandbox.Root, paths)
}

func (o sandboxBatchEditOperations) ClosestLines(content, needle string) string {
	return agent.ClosestLines(content, needle)
}

type batchEditPresenter struct {
	root string
}

func (p batchEditPresenter) EditFilesSucceeded(paths []string) {
	for _, abs := range paths {
		rel, _ := filepath.Rel(p.root, abs)
		_, _ = fmt.Fprintln(agent.EngineWriter(),
			core.Tint(core.ColorYellow, "  ✏ EDITED "+core.LogSafe(rel)+" (atomic set)"))
	}
}

func toolEditFiles(s *agent.Sandbox, a agent.ToolArgs) string {
	ops := sandboxBatchEditOperations{sandbox: s}
	h := toolhandler.NewBatchEditHandler(ops, batchEditPresenter{root: s.Root})
	return h.EditFiles(a, a["edits"])
}
