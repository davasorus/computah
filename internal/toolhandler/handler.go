// Package toolhandler contains stateless tool-handler behavior. The caller
// supplies narrowed interfaces for argument access and host operations.
// Runtime, session, approval, mutation, and presentation state stay in the
// caller.
package toolhandler

import "context"

// Args exposes the model-supplied arguments needed by file handlers. Context
// is the turn-scoped operation context.
type Args interface {
	Str(key string) string
	Num(key string) int
	Bool(key string) bool
	Context() context.Context
}

// FileOperations performs read-only file operations within one confined root.
// Implementations own path validation and any search inclusion policy.
type FileOperations interface {
	Read(path string, offset, limit int) string
	ListDir(path string) string
	Glob(pattern, path string) string
	Tree(path string, depth int) string
	Search(ctx context.Context, pattern, path string) string
}

// FileHandler implements the read-only filesystem tools. It has no state and
// does not access the runtime, a session, or process-level presentation.
type FileHandler struct {
	ops FileOperations
}

// NewFileHandler returns handlers that delegate operations to ops.
func NewFileHandler(ops FileOperations) FileHandler {
	return FileHandler{ops: ops}
}

// ReadFile reads one text file, optionally with a line window.
func (h FileHandler) ReadFile(a Args) string {
	return h.ops.Read(a.Str("path"), a.Num("offset"), a.Num("limit"))
}

// ListDir lists one directory.
func (h FileHandler) ListDir(a Args) string {
	return h.ops.ListDir(a.Str("path"))
}

// Glob finds files whose base names match a pattern.
func (h FileHandler) Glob(a Args) string {
	return h.ops.Glob(a.Str("pattern"), a.Str("path"))
}

// Tree renders a depth-limited directory tree.
func (h FileHandler) Tree(a Args) string {
	return h.ops.Tree(a.Str("path"), a.Num("depth"))
}

// SearchFiles finds text that matches a regular expression. The operation
// receives the turn context so host-side search filters can stop on cancel.
func (h FileHandler) SearchFiles(a Args) string {
	return h.ops.Search(a.Context(), a.Str("pattern"), a.Str("path"))
}
