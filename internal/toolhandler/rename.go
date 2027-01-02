package toolhandler

import (
	"context"
	"fmt"
	"strings"
)

// RenameRequest is one rename_symbol request. File is the model-supplied
// display path. The host resolves it before reading or running gopls.
type RenameRequest struct {
	File    string
	Symbol  string
	NewName string
}

// RenameCommand is one resolved gopls invocation. Path is absolute and Offset
// is the byte offset of the selected identifier in that file.
type RenameCommand struct {
	Path    string
	Offset  int
	NewName string
}

// RenameOperations are host-owned filesystem, toolchain, and mutation effects.
// The handler never resolves paths, starts processes, or applies patches.
type RenameOperations interface {
	Available() bool
	Resolve(ctx context.Context, path string) (string, error)
	ReadFile(ctx context.Context, path string) ([]byte, error)
	Rename(ctx context.Context, cmd RenameCommand) ([]byte, error)
	ApplyRenameDiff(ctx context.Context, patch []byte) ([]string, error)
	RelativePaths(paths []string) []string
}

// RenamePresenter owns terminal presentation after a successful mutation.
type RenamePresenter interface {
	RenameSucceeded(symbol, newName string, files int)
}

// RenameHandler coordinates one scope-aware rename. It has no process,
// runtime, session, mutation, or presentation state.
type RenameHandler struct {
	ops       RenameOperations
	presenter RenamePresenter
}

// NewRenameHandler returns a stateless rename coordinator.
func NewRenameHandler(ops RenameOperations, presenter RenamePresenter) RenameHandler {
	return RenameHandler{ops: ops, presenter: presenter}
}

// RenameSymbol finds the first standalone identifier in the requested file,
// asks the host to run gopls, and applies the returned unified diff through the
// host's normal mutation transaction.
func (h RenameHandler) RenameSymbol(ctx context.Context, req RenameRequest) string {
	if !h.ops.Available() {
		return "ERROR: gopls is not installed (go install golang.org/x/tools/gopls@latest). " +
			"Fall back to edit_files: change the declaration and every caller in one atomic set."
	}
	req.File = strings.TrimSpace(req.File)
	req.Symbol = strings.TrimSpace(req.Symbol)
	req.NewName = strings.TrimSpace(req.NewName)
	if req.File == "" || req.Symbol == "" || req.NewName == "" {
		return "ERROR: file, symbol, and new_name are all required"
	}
	abs, err := h.ops.Resolve(ctx, req.File)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	data, err := h.ops.ReadFile(ctx, abs)
	if err != nil {
		return "ERROR: cannot read " + req.File + ": " + err.Error()
	}
	offset := FindIdentOffset(string(data), req.Symbol)
	if offset < 0 {
		return fmt.Sprintf("ERROR: identifier %q not found in %s — open the file and rename by edit_files instead", req.Symbol, req.File)
	}
	out, err := h.ops.Rename(ctx, RenameCommand{Path: abs, Offset: offset, NewName: req.NewName})
	if err != nil {
		return fmt.Sprintf("ERROR: gopls rename failed: %s\n%s\nFall back to edit_files if this symbol is tricky.",
			err, tail(string(out), 1024))
	}
	if len(out) == 0 {
		return "ERROR: gopls rename produced no diff — nothing applied"
	}
	paths, err := h.ops.ApplyRenameDiff(ctx, out)
	if err != nil {
		return "ERROR: gopls rename was not applied: " + err.Error()
	}
	h.presenter.RenameSucceeded(req.Symbol, req.NewName, len(paths))
	return fmt.Sprintf("OK: renamed %s → %s across %d file(s): %s — run go_diagnostics or the verify command to confirm the build.",
		req.Symbol, req.NewName, len(paths), strings.Join(h.ops.RelativePaths(paths), ", "))
}

// FindIdentOffset returns the byte offset of the first occurrence of ident
// that stands alone rather than inside a longer identifier.
func FindIdentOffset(src, ident string) int {
	isWord := func(b byte) bool {
		return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
	}
	from := 0
	for {
		i := strings.Index(src[from:], ident)
		if i < 0 {
			return -1
		}
		pos := from + i
		leftOK := pos == 0 || !isWord(src[pos-1])
		rightPos := pos + len(ident)
		rightOK := rightPos >= len(src) || !isWord(src[rightPos])
		if leftOK && rightOK {
			return pos
		}
		from = pos + len(ident)
	}
}
