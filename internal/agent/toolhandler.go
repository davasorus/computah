package agent

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/davasorus/computah/internal/toolhandler"
	filetool "github.com/davasorus/computah/internal/tools/file"
)

// sandboxFileOperations adapts the session-scoped Sandbox to the read-only
// file-handler contract. Path validation and Git-aware search policy remain in
// the agent; the handler package only coordinates arguments and operations.
type sandboxFileOperations struct {
	sandbox *Sandbox
}

func (o sandboxFileOperations) Read(path string, offset, limit int) string {
	return filetool.Root{Path: o.sandbox.Root}.Read(path, offset, limit)
}

func (o sandboxFileOperations) ListDir(path string) string {
	return filetool.Root{Path: o.sandbox.Root}.ListDir(path)
}

func (o sandboxFileOperations) Glob(pattern, path string) string {
	return filetool.Root{Path: o.sandbox.Root}.Glob(pattern, path)
}

func (o sandboxFileOperations) Tree(path string, depth int) string {
	return filetool.Root{Path: o.sandbox.Root}.Tree(path, depth)
}

func (o sandboxFileOperations) Search(ctx context.Context, pattern, path string) string {
	root, err := o.sandbox.resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	searchable := gitSearchablePaths(ctx, root)
	var include func(string) bool
	if searchable != nil {
		include = func(path string) bool { return searchable[path] }
	}
	return filetool.Root{Path: root}.Search(pattern, ".", include)
}

func (s *Sandbox) fileToolHandler() toolhandler.FileHandler {
	return toolhandler.NewFileHandler(sandboxFileOperations{sandbox: s})
}

// gitSearchablePaths returns the set of absolute paths that Git considers
// part of the work tree: tracked files plus untracked files that are not
// ignored. It returns nil outside a repository or when Git fails, so the
// caller can fall back to a full filesystem walk. Generated artifacts such
// as .bak files and build output are omitted when they are ignored.
func gitSearchablePaths(ctx context.Context, root string) map[string]bool {
	out, code, err := ExecGitReadContext(ctx, root, "ls-files", "-co", "--exclude-standard")
	if err != nil || code != 0 {
		return nil
	}
	paths := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		paths[filepath.Join(root, filepath.FromSlash(line))] = true
	}
	if len(paths) == 0 {
		return nil
	}
	return paths
}
