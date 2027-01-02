package toolhandler

import (
	"context"
	"strings"
	"testing"
)

type fakeEditOperations struct {
	writeResult *WriteResult
	writeReject *Rejection
	editResult  *EditResult
	editReject  *Rejection
	hookOutput  string
	hookOK      bool
	calls       *[]string
}

func (f *fakeEditOperations) WriteFile(_ context.Context, req WriteRequest) (*WriteResult, *Rejection) {
	*f.calls = append(*f.calls, "write:"+req.Path)
	return f.writeResult, f.writeReject
}

func (f *fakeEditOperations) EditFile(_ context.Context, req EditRequest) (*EditResult, *Rejection) {
	*f.calls = append(*f.calls, "edit:"+req.Path)
	return f.editResult, f.editReject
}

func (f *fakeEditOperations) RunPostEditHook(_ context.Context, path string) (string, bool) {
	*f.calls = append(*f.calls, "hook:"+path)
	return f.hookOutput, f.hookOK
}

type fakeEditPresenter struct {
	calls *[]string
}

func (f *fakeEditPresenter) WriteSucceeded(WriteResult) {
	*f.calls = append(*f.calls, "present:write")
}
func (f *fakeEditPresenter) EditSucceeded(EditResult) {
	*f.calls = append(*f.calls, "present:edit")
}
func (f *fakeEditPresenter) WriteRejected(WriteRequest, *Rejection) {
	*f.calls = append(*f.calls, "present:write-reject")
}
func (f *fakeEditPresenter) EditRejected(EditRequest, *Rejection) {
	*f.calls = append(*f.calls, "present:edit-reject")
}

func TestEditHandlerPresentsBeforePostEditHook(t *testing.T) {
	var calls []string
	ops := &fakeEditOperations{
		writeResult: &WriteResult{Path: "a.txt", FullPath: "/work/a.txt", Bytes: 3, Content: "new"},
		hookOK:      true,
		calls:       &calls,
	}
	presenter := &fakeEditPresenter{calls: &calls}
	h := NewEditHandler(ops, presenter)

	got := h.WriteFile(fakeArgs{"path": "a.txt", "content": "new"})
	if got != "OK: wrote 3 bytes to a.txt" {
		t.Fatalf("result = %q", got)
	}
	want := []string{"write:a.txt", "present:write", "hook:/work/a.txt"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("call order = %v, want %v", calls, want)
	}
}

func TestEditHandlerRunsPostEditHookForEdits(t *testing.T) {
	var calls []string
	ops := &fakeEditOperations{
		editResult: &EditResult{Path: "a.txt", FullPath: "/work/a.txt", Previous: "old", Content: "new", Replacements: 1},
		hookOK:     true,
		calls:      &calls,
	}
	presenter := &fakeEditPresenter{calls: &calls}
	h := NewEditHandler(ops, presenter)

	got := h.EditFile(fakeArgs{"path": "a.txt", "old_str": "old", "new_str": "new"})
	wantResult := "OK: replaced 1 occurrence(s) in a.txt\nDiff of the change:\n@@ -1,1 +1,1 @@\n- old\n+ new\n"
	if got != wantResult {
		t.Fatalf("result = %q, want %q", got, wantResult)
	}
	want := []string{"edit:a.txt", "present:edit", "hook:/work/a.txt"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("call order = %v, want %v", calls, want)
	}
}

func TestEditHandlerHookFailurePreservesSuccess(t *testing.T) {
	var calls []string
	ops := &fakeEditOperations{
		writeResult: &WriteResult{Path: "a.txt", FullPath: "/work/a.txt", Bytes: 3, Content: "new"},
		hookOutput:  "broken",
		hookOK:      false,
		calls:       &calls,
	}
	h := NewEditHandler(ops, &fakeEditPresenter{calls: &calls})

	got := h.WriteFile(fakeArgs{"path": "a.txt", "content": "new"})
	if !strings.HasPrefix(got, "OK:") || !strings.Contains(got, "post_edit hook failed") || !strings.Contains(got, "broken") {
		t.Fatalf("result = %q", got)
	}
}

func TestEditHandlerRejectsBeforePresentationAndHook(t *testing.T) {
	var calls []string
	ops := &fakeEditOperations{
		writeReject: &Rejection{Message: "ERROR: rejected", Kind: RejectWriteProtected},
		editReject:  &Rejection{Message: "ERROR: rejected", Kind: RejectEditAmbiguous},
		hookOK:      true,
		calls:       &calls,
	}
	presenter := &fakeEditPresenter{calls: &calls}
	h := NewEditHandler(ops, presenter)

	if got := h.WriteFile(fakeArgs{"path": "secret", "content": "x"}); got != "ERROR: rejected" {
		t.Fatalf("write result = %q", got)
	}
	if got := h.EditFile(fakeArgs{"path": "a.txt", "old_str": "a", "new_str": "b"}); got != "ERROR: rejected" {
		t.Fatalf("edit result = %q", got)
	}
	want := []string{"write:secret", "present:write-reject", "edit:a.txt", "present:edit-reject"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("call order = %v, want %v", calls, want)
	}
}
