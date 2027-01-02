package toolhandler

import (
	"context"
	"strings"
	"testing"
)

type fakeBatchOperations struct {
	resolved     map[string]string
	contents     map[string][]byte
	rejectPath   string
	closest      string
	hookOutput   string
	hookOK       bool
	calls        *[]string
	applyReject  *BatchEditRejection
	resolveCalls int
	readCalls    int
}

func (f *fakeBatchOperations) ResolveEdit(_ context.Context, path string) (string, *BatchEditRejection) {
	f.resolveCalls++
	*f.calls = append(*f.calls, "resolve:"+path)
	if path == f.rejectPath {
		return "", &BatchEditRejection{Message: "targets protected path " + path}
	}
	if resolved := f.resolved[path]; resolved != "" {
		return resolved, nil
	}
	return "/work/" + path, nil
}

func (f *fakeBatchOperations) ReadEditFile(_ context.Context, path string) ([]byte, *BatchEditRejection) {
	f.readCalls++
	*f.calls = append(*f.calls, "read:"+path)
	content, ok := f.contents[path]
	if !ok {
		return nil, &BatchEditRejection{Message: "cannot read"}
	}
	return append([]byte(nil), content...), nil
}

func (f *fakeBatchOperations) ApplyEdits(_ context.Context, files []EditFile) *BatchEditRejection {
	*f.calls = append(*f.calls, "apply")
	for _, file := range files {
		f.contents[file.Path] = append([]byte(nil), file.Content...)
	}
	return f.applyReject
}

func (f *fakeBatchOperations) RunPostEditHook(_ context.Context, path string) (string, bool) {
	*f.calls = append(*f.calls, "hook:"+path)
	return f.hookOutput, f.hookOK
}

func (f *fakeBatchOperations) RelativePaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, path := range paths {
		out[i] = strings.TrimPrefix(path, "/work/")
	}
	return out
}

func (f *fakeBatchOperations) ClosestLines(_, _ string) string { return f.closest }

type fakeBatchPresenter struct {
	paths *[]string
	calls *[]string
}

func (f *fakeBatchPresenter) EditFilesSucceeded(paths []string) {
	if f.paths != nil {
		*f.paths = append([]string(nil), paths...)
	}
	if f.calls != nil {
		*f.calls = append(*f.calls, "present")
	}
}

func TestBatchEditHandlerComposesEditsBeforeSingleApply(t *testing.T) {
	var calls []string
	var presented []string
	ops := &fakeBatchOperations{
		resolved: map[string]string{"a.txt": "/work/a.txt", "b.txt": "/work/b.txt"},
		contents: map[string][]byte{
			"/work/a.txt": []byte("alpha beta\n"),
			"/work/b.txt": []byte("old\n"),
		},
		hookOK: true,
		calls:  &calls,
	}
	h := NewBatchEditHandler(ops, &fakeBatchPresenter{paths: &presented, calls: &calls})

	got := h.EditFiles(fakeArgs{}, []any{
		map[string]any{"path": "a.txt", "old_str": "alpha", "new_str": "ALPHA"},
		map[string]any{"path": "a.txt", "old_str": "beta", "new_str": "BETA"},
		map[string]any{"path": "b.txt", "old_str": "old", "new_str": "new"},
	})

	if !strings.HasPrefix(got, "OK: applied 3 edit(s) across 2 file(s) atomically:") {
		t.Fatalf("result = %q", got)
	}
	if got := string(ops.contents["/work/a.txt"]); got != "ALPHA BETA\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := string(ops.contents["/work/b.txt"]); got != "new\n" {
		t.Fatalf("b.txt = %q", got)
	}
	if ops.resolveCalls != 3 || ops.readCalls != 2 {
		t.Fatalf("resolve calls = %d, read calls = %d; want 3 and 2", ops.resolveCalls, ops.readCalls)
	}
	want := []string{
		"resolve:a.txt", "read:/work/a.txt",
		"resolve:a.txt", "resolve:b.txt", "read:/work/b.txt",
		"apply", "present", "hook:/work/a.txt", "hook:/work/b.txt",
	}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("call order = %v, want %v", calls, want)
	}
	if strings.Join(presented, ",") != "/work/a.txt,/work/b.txt" {
		t.Fatalf("presented paths = %v", presented)
	}
}

func TestBatchEditHandlerRejectsBeforeAnyApply(t *testing.T) {
	var calls []string
	var presented []string
	ops := &fakeBatchOperations{
		contents: map[string][]byte{"/work/a.txt": []byte("alpha\n")},
		hookOK:   true,
		calls:    &calls,
	}
	h := NewBatchEditHandler(ops, &fakeBatchPresenter{paths: &presented, calls: &calls})

	got := h.EditFiles(fakeArgs{}, []any{
		map[string]any{"path": "a.txt", "old_str": "alpha", "new_str": "ALPHA"},
		map[string]any{"path": "a.txt", "old_str": "missing", "new_str": "x"},
	})

	if !strings.Contains(got, "old_str not found") || !strings.Contains(got, "nothing applied") {
		t.Fatalf("result = %q", got)
	}
	for _, call := range calls {
		if call == "apply" || call == "present" {
			t.Fatalf("rejected batch must not write or present: %v", calls)
		}
	}
	if got := string(ops.contents["/work/a.txt"]); got != "alpha\n" {
		t.Fatalf("rejected batch changed content to %q", got)
	}
}

func TestBatchEditHandlerProtectedPathUsesHostMessage(t *testing.T) {
	var calls []string
	ops := &fakeBatchOperations{
		rejectPath: "server.pem",
		calls:      &calls,
	}
	h := NewBatchEditHandler(ops, &fakeBatchPresenter{calls: &calls})

	got := h.EditFiles(fakeArgs{}, []any{
		map[string]any{"path": "server.pem", "old_str": "KEY", "new_str": "X"},
	})
	if !strings.Contains(got, "protected") || !strings.Contains(got, "nothing applied") {
		t.Fatalf("result = %q", got)
	}
}

func TestBatchEditHandlerPostEditHookFailureKeepsSuccess(t *testing.T) {
	var calls []string
	ops := &fakeBatchOperations{
		contents:   map[string][]byte{"/work/a.txt": []byte("old")},
		hookOutput: "broken",
		hookOK:     false,
		calls:      &calls,
	}
	h := NewBatchEditHandler(ops, &fakeBatchPresenter{calls: &calls})

	got := h.EditFiles(fakeArgs{}, []any{
		map[string]any{"path": "a.txt", "old_str": "old", "new_str": "new"},
	})
	if !strings.HasPrefix(got, "OK:") || !strings.Contains(got, "post_edit hook failed for a.txt") || !strings.Contains(got, "broken") {
		t.Fatalf("result = %q", got)
	}
}
