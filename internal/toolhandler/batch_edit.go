package toolhandler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// BatchEdit is one edit in an atomic edit_files request.
type BatchEdit struct {
	Path   string `json:"path"`
	OldStr string `json:"old_str"`
	NewStr string `json:"new_str"`
}

// EditFile is one file's complete next version. The host resolves and confines
// Path, applies protected-path policy, and reads the current bytes.
type EditFile struct {
	Path    string
	Content []byte
}

// BatchEditRejection stops the complete batch before any write.
type BatchEditRejection struct {
	Message string
}

// BatchEditOperations are session-owned effects. The host owns path resolution,
// protected-path policy, current-file reads, and the atomic mutation
// transaction. The handler owns validation and composition order.
type BatchEditOperations interface {
	ResolveEdit(ctx context.Context, path string) (string, *BatchEditRejection)
	ReadEditFile(ctx context.Context, path string) ([]byte, *BatchEditRejection)
	ApplyEdits(ctx context.Context, files []EditFile) *BatchEditRejection
	RunPostEditHook(ctx context.Context, path string) (string, bool)
	RelativePaths(paths []string) []string
	ClosestLines(content, needle string) string
}

// BatchEditPresenter owns terminal presentation after the atomic commit.
type BatchEditPresenter interface {
	EditFilesSucceeded(paths []string)
}

// BatchEditHandler validates and composes an atomic multi-file edit. It has no
// runtime, session, mutation, approval, or presentation state.
type BatchEditHandler struct {
	ops       BatchEditOperations
	presenter BatchEditPresenter
}

// NewBatchEditHandler returns a stateless batch-edit coordinator.
func NewBatchEditHandler(ops BatchEditOperations, presenter BatchEditPresenter) BatchEditHandler {
	return BatchEditHandler{ops: ops, presenter: presenter}
}

// EditFiles validates all edits before any write, then commits the complete
// set and runs post-edit hooks in first-seen path order.
func (h BatchEditHandler) EditFiles(a Args, rawEdits any) string {
	raw, err := json.Marshal(rawEdits)
	if err != nil {
		return "ERROR: bad edits payload"
	}
	var edits []BatchEdit
	if err := json.Unmarshal(raw, &edits); err != nil {
		return "ERROR: edits must be an array of {path, old_str, new_str}"
	}
	if len(edits) == 0 {
		return "ERROR: no edits provided"
	}

	working := map[string][]byte{}
	order := make([]string, 0, len(edits))
	for i, edit := range edits {
		if edit.Path == "" {
			return fmt.Sprintf("ERROR: edit %d has no path — nothing applied", i+1)
		}
		abs, rejection := h.ops.ResolveEdit(a.Context(), edit.Path)
		if rejection != nil {
			return fmt.Sprintf("ERROR: edit %d: %s — nothing applied", i+1, rejection.Message)
		}
		data, ok := working[abs]
		if !ok {
			read, rejection := h.ops.ReadEditFile(a.Context(), abs)
			if rejection != nil {
				return fmt.Sprintf("ERROR: edit %d: cannot read %s: %s — nothing applied", i+1, edit.Path, rejection.Message)
			}
			data = read
			working[abs] = append([]byte(nil), data...)
			order = append(order, abs)
		}
		if edit.OldStr == "" {
			return fmt.Sprintf("ERROR: edit %d (%s): old_str is empty — nothing applied", i+1, edit.Path)
		}
		content := string(data)
		n := strings.Count(content, edit.OldStr)
		if n == 0 {
			return fmt.Sprintf("ERROR: edit %d (%s): old_str not found. %s — nothing applied.",
				i+1, edit.Path, h.ops.ClosestLines(content, edit.OldStr))
		}
		if n > 1 {
			return fmt.Sprintf("ERROR: edit %d (%s): old_str appears %d times — make it unique. Nothing applied.", i+1, edit.Path, n)
		}
		working[abs] = []byte(strings.Replace(content, edit.OldStr, edit.NewStr, 1))
	}

	files := make([]EditFile, 0, len(order))
	for _, path := range order {
		files = append(files, EditFile{Path: path, Content: working[path]})
	}
	if rejection := h.ops.ApplyEdits(a.Context(), files); rejection != nil {
		return "ERROR: " + rejection.Message
	}
	h.presenter.EditFilesSucceeded(order)
	var warnings strings.Builder
	for _, path := range order {
		if output, ok := h.ops.RunPostEditHook(a.Context(), path); !ok {
			fmt.Fprintf(&warnings, "post_edit hook failed for %s:\n%s\n",
				h.relativePath(path), tail(output, 512))
		}
	}
	result := fmt.Sprintf("OK: applied %d edit(s) across %d file(s) atomically: %s",
		len(edits), len(order), strings.Join(h.ops.RelativePaths(order), ", "))
	if warnings.Len() > 0 {
		result += "\nWARNINGS:\n" + warnings.String()
	}
	return result
}

func (h BatchEditHandler) relativePath(path string) string {
	paths := h.ops.RelativePaths([]string{path})
	if len(paths) == 0 {
		return path
	}
	return paths[0]
}
