package toolhandler

import (
	"context"
	"fmt"
)

// WriteRequest is one complete write_file request.
type WriteRequest struct {
	Path    string
	Content string
}

// EditRequest describes one edit_file request.
type EditRequest struct {
	Path       string
	OldText    string
	NewText    string
	ReplaceAll bool
}

// WriteResult is the semantic outcome of a write_file operation.
type WriteResult struct {
	Path      string // display path supplied by the model
	FullPath  string // confined target path
	Bytes     int
	Overwrote bool
	Previous  string
	Content   string
	Backup    string
}

// EditResult is the semantic outcome of an edit_file operation.
type EditResult struct {
	Path         string
	FullPath     string
	Previous     string
	Content      string
	Replacements int
	Backup       string
	FuzzyMatch   bool
}

// Rejection is a failed request. Kind describes its presentation.
type Rejection struct {
	Message string
	Kind    RejectionKind
	Detail  string
	Count   int
}

// RejectionKind lets the host preserve the existing terminal output style.
type RejectionKind int

const (
	RejectGeneric RejectionKind = iota
	RejectWriteProtected
	RejectWriteDirectory
	RejectWritePlaceholder
	RejectWritePath
	RejectWriteSilent
	RejectEditProtected
	RejectEditNotFound
	RejectEditAmbiguous
)

// EditOperations are session-owned effects. Path validation, protected-path
// checks, backups, and mutation transactions stay here. The hook runs after
// presentation so existing event ordering is preserved.
type EditOperations interface {
	WriteFile(ctx context.Context, req WriteRequest) (*WriteResult, *Rejection)
	EditFile(ctx context.Context, req EditRequest) (*EditResult, *Rejection)
	RunPostEditHook(ctx context.Context, path string) (string, bool)
}

// EditPresenter owns terminal and structured presentation.
type EditPresenter interface {
	WriteSucceeded(WriteResult)
	EditSucceeded(EditResult)
	WriteRejected(WriteRequest, *Rejection)
	EditRejected(EditRequest, *Rejection)
}

// EditHandler coordinates write and edit requests. It has no state.
type EditHandler struct {
	ops       EditOperations
	presenter EditPresenter
}

func NewEditHandler(ops EditOperations, presenter EditPresenter) EditHandler {
	return EditHandler{ops: ops, presenter: presenter}
}

func (h EditHandler) WriteFile(a Args) string {
	req := WriteRequest{Path: a.Str("path"), Content: a.Str("content")}
	result, rejection := h.ops.WriteFile(a.Context(), req)
	if rejection != nil {
		h.presenter.WriteRejected(req, rejection)
		return rejection.Message
	}
	h.presenter.WriteSucceeded(*result)
	hookOutput, hookOK := h.ops.RunPostEditHook(a.Context(), result.FullPath)
	out := fmt.Sprintf("OK: wrote %d bytes to %s", result.Bytes, result.Path)
	if result.Overwrote {
		if rendered := result.renderedDiff(); rendered != "" {
			out += "\nDiff vs the previous content:\n" + rendered
		}
	}
	if !hookOK {
		out += "\nWARNING — post_edit hook failed:\n" + tail(hookOutput, 2048)
	}
	return out
}

func (h EditHandler) EditFile(a Args) string {
	req := EditRequest{
		Path:       a.Str("path"),
		OldText:    a.Str("old_str"),
		NewText:    a.Str("new_str"),
		ReplaceAll: a.Bool("replace_all"),
	}
	result, rejection := h.ops.EditFile(a.Context(), req)
	if rejection != nil {
		h.presenter.EditRejected(req, rejection)
		return rejection.Message
	}
	h.presenter.EditSucceeded(*result)
	hookOutput, hookOK := h.ops.RunPostEditHook(a.Context(), result.FullPath)
	fuzzyNote := ""
	if result.FuzzyMatch {
		fuzzyNote = " [whitespace-normalized match]"
	}
	out := fmt.Sprintf("OK: replaced %d occurrence(s) in %s%s", result.Replacements, result.Path, fuzzyNote)
	if rendered := result.renderedDiff(); rendered != "" {
		out += "\nDiff of the change:\n" + rendered
	}
	if !hookOK {
		out += "\nWARNING — post_edit hook failed:\n" + tail(hookOutput, 2048)
	}
	return out
}

func (r *WriteResult) renderedDiff() string {
	return renderDiff(r.Previous, r.Content)
}

func (r *EditResult) renderedDiff() string {
	return renderDiff(r.Previous, r.Content)
}
