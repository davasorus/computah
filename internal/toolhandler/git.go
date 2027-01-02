package toolhandler

import (
	"context"
	"strings"

	"github.com/davasorus/computah/internal/gitx"
)

// GitResult is one completed read-only Git command. The host owns command
// execution and exit-code classification.
type GitResult struct {
	Output string
	Code   int
	Err    error
}

// GitOperations are the host-owned path and Git effects. ResolvePath applies
// workspace confinement. The handler never starts a Git process.
type GitOperations interface {
	ResolvePath(ctx context.Context, path string) (string, error)
	Log(ctx context.Context, path string, count int) GitResult
	Blame(ctx context.Context, path string, start, end int) GitResult
	Show(ctx context.Context, ref string) GitResult
}

// GitHandler coordinates the read-only semantic Git tools. It owns argument
// validation, defaults, and the ref option guard, but no process or session
// state.
type GitHandler struct {
	ops GitOperations
}

// NewGitHandler returns a stateless Git tool coordinator.
func NewGitHandler(ops GitOperations) GitHandler {
	return GitHandler{ops: ops}
}

// Log returns recent commits, optionally scoped to one confined path.
func (h GitHandler) Log(a Args) string {
	path := strings.TrimSpace(a.Str("path"))
	if path != "" {
		resolved, err := h.ops.ResolvePath(a.Context(), path)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		path = resolved
	}
	result := h.ops.Log(a.Context(), path, a.Num("count"))
	return gitx.LogResult(result.Output, result.Code, result.Err)
}

// Blame returns line ownership for a required confined file and an optional
// line range.
func (h GitHandler) Blame(a Args) string {
	file := strings.TrimSpace(a.Str("file"))
	if file == "" {
		return "ERROR: file is required"
	}
	abs, err := h.ops.ResolvePath(a.Context(), file)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	result := h.ops.Blame(a.Context(), abs, a.Num("start_line"), a.Num("end_line"))
	return gitx.BlameResult(file, result.Output, result.Code, result.Err)
}

// Show returns one commit. The ref defaults to HEAD and must not look like a
// command-line option.
func (h GitHandler) Show(a Args) string {
	ref := strings.TrimSpace(a.Str("ref"))
	if ref == "" {
		ref = "HEAD"
	}
	if strings.HasPrefix(ref, "-") {
		return "ERROR: invalid ref (must not start with '-')"
	}
	result := h.ops.Show(a.Context(), ref)
	return gitx.ShowResult(ref, result.Output, result.Code, result.Err)
}
