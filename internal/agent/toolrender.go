package agent

import (
	"path/filepath"
	"strings"

	"github.com/davasorus/computah/internal/toolrender"
)

// toolCallDisplay renders tool arguments for the user without changing the
// arguments sent to the model.
func toolCallDisplay(tool, argsJSON string) string {
	return toolrender.Call(tool, argsJSON, toolrender.CallOptions{
		DisplayPath: displayPath,
		Truncate:    preview,
	})
}

func displayPath(path string) string {
	if path == "" || curRoot == "" {
		return path
	}
	rel, err := filepath.Rel(curRoot, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return rel
}
