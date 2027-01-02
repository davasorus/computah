package toolhandler

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeRenameOperations struct {
	available  bool
	resolved   string
	resolveErr error
	content    []byte
	readErr    error
	diff       []byte
	renameErr  error
	paths      []string
	applyErr   error
	relative   []string
	calls      []string
	ctx        context.Context
	resolve    string
	readPath   string
	command    RenameCommand
	patch      []byte
}

func (f *fakeRenameOperations) Available() bool {
	f.calls = append(f.calls, "available")
	return f.available
}

func (f *fakeRenameOperations) Resolve(ctx context.Context, path string) (string, error) {
	f.calls = append(f.calls, "resolve")
	f.ctx = ctx
	f.resolve = path
	return f.resolved, f.resolveErr
}

func (f *fakeRenameOperations) ReadFile(ctx context.Context, path string) ([]byte, error) {
	f.calls = append(f.calls, "read")
	f.ctx = ctx
	f.readPath = path
	return f.content, f.readErr
}

func (f *fakeRenameOperations) Rename(ctx context.Context, cmd RenameCommand) ([]byte, error) {
	f.calls = append(f.calls, "rename")
	f.ctx = ctx
	f.command = cmd
	return f.diff, f.renameErr
}

func (f *fakeRenameOperations) ApplyRenameDiff(ctx context.Context, patch []byte) ([]string, error) {
	f.calls = append(f.calls, "apply")
	f.ctx = ctx
	f.patch = patch
	return f.paths, f.applyErr
}

func (f *fakeRenameOperations) RelativePaths(paths []string) []string {
	f.calls = append(f.calls, "relative")
	return f.relative
}

type fakeRenamePresenter struct {
	calls   int
	symbol  string
	newName string
	files   int
}

func (f *fakeRenamePresenter) RenameSucceeded(symbol, newName string, files int) {
	f.calls++
	f.symbol = symbol
	f.newName = newName
	f.files = files
}

func availableRenameOperations() *fakeRenameOperations {
	return &fakeRenameOperations{
		available: true,
		resolved:  "/work/config.go",
		content:   []byte("package p\nvar Old = 1\n"),
		diff:      []byte("diff --git a/config.go b/config.go\n"),
		paths:     []string{"/work/config.go"},
		relative:  []string{"config.go"},
	}
}

func TestRenameHandlerUnavailableChecksToolchainFirst(t *testing.T) {
	ops := &fakeRenameOperations{}
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{})
	want := "ERROR: gopls is not installed (go install golang.org/x/tools/gopls@latest). Fall back to edit_files: change the declaration and every caller in one atomic set."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if strings.Join(ops.calls, "|") != "available" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestRenameHandlerRequiresAllArguments(t *testing.T) {
	ops := availableRenameOperations()
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old"})
	if got != "ERROR: file, symbol, and new_name are all required" {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "available" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestRenameHandlerResolveFailure(t *testing.T) {
	ops := availableRenameOperations()
	ops.resolveErr = errors.New("path escapes root")
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "../x.go", Symbol: "Old", NewName: "New"})
	if got != "ERROR: path escapes root" {
		t.Fatalf("result = %q", got)
	}
	if ops.resolve != "../x.go" {
		t.Fatalf("resolved path = %q", ops.resolve)
	}
}

func TestRenameHandlerReadFailure(t *testing.T) {
	ops := availableRenameOperations()
	ops.readErr = errors.New("permission denied")
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old", NewName: "New"})
	want := "ERROR: cannot read config.go: permission denied"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if ops.readPath != "/work/config.go" {
		t.Fatalf("read path = %q", ops.readPath)
	}
}

func TestRenameHandlerIdentifierNotFound(t *testing.T) {
	ops := availableRenameOperations()
	ops.content = []byte("package p\nvar Older = 1\n")
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old", NewName: "New"})
	want := `ERROR: identifier "Old" not found in config.go — open the file and rename by edit_files instead`
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestRenameHandlerGoplsFailure(t *testing.T) {
	ops := availableRenameOperations()
	ops.diff = []byte("rename failed")
	ops.renameErr = errors.New("exit status 1")
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old", NewName: "New"})
	want := "ERROR: gopls rename failed: exit status 1\nrename failed\nFall back to edit_files if this symbol is tricky."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestRenameHandlerEmptyDiff(t *testing.T) {
	ops := availableRenameOperations()
	ops.diff = nil
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old", NewName: "New"})
	if got != "ERROR: gopls rename produced no diff — nothing applied" {
		t.Fatalf("result = %q", got)
	}
}

func TestRenameHandlerApplyFailure(t *testing.T) {
	ops := availableRenameOperations()
	ops.applyErr = errors.New("patch does not apply")
	h := NewRenameHandler(ops, &fakeRenamePresenter{})
	got := h.RenameSymbol(context.Background(), RenameRequest{File: "config.go", Symbol: "Old", NewName: "New"})
	if got != "ERROR: gopls rename was not applied: patch does not apply" {
		t.Fatalf("result = %q", got)
	}
}

func TestRenameHandlerSuccessDelegatesMutationAndPresentation(t *testing.T) {
	ops := availableRenameOperations()
	presenter := &fakeRenamePresenter{}
	h := NewRenameHandler(ops, presenter)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")
	req := RenameRequest{File: " config.go ", Symbol: " Old ", NewName: " New "}

	got := h.RenameSymbol(ctx, req)
	want := "OK: renamed Old → New across 1 file(s): config.go — run go_diagnostics or the verify command to confirm the build."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if strings.Join(ops.calls, "|") != "available|resolve|read|rename|apply|relative" {
		t.Fatalf("calls = %v", ops.calls)
	}
	if ops.ctx != ctx {
		t.Fatal("turn context was not propagated")
	}
	if ops.resolve != "config.go" || ops.readPath != "/work/config.go" {
		t.Fatalf("paths = %q, %q", ops.resolve, ops.readPath)
	}
	wantCommand := RenameCommand{Path: "/work/config.go", Offset: 14, NewName: "New"}
	if !reflect.DeepEqual(ops.command, wantCommand) {
		t.Fatalf("command = %#v, want %#v", ops.command, wantCommand)
	}
	if string(ops.patch) != string(ops.diff) {
		t.Fatalf("patch = %q", ops.patch)
	}
	if presenter.calls != 1 || presenter.symbol != "Old" || presenter.newName != "New" || presenter.files != 1 {
		t.Fatalf("presenter = %#v", presenter)
	}
}

func TestFindIdentOffsetBoundaries(t *testing.T) {
	src := "var xConfig int\nConfig := 1\nfoo.Config = 2\n"
	off := FindIdentOffset(src, "Config")
	if off < 0 || src[off:off+len("Config")] != "Config" {
		t.Fatalf("offset %d wrong", off)
	}
	if off <= strings.Index(src, "xConfig") {
		t.Fatal("must not match inside xConfig")
	}
	if FindIdentOffset("no match here", "Zzz") != -1 {
		t.Fatal("absent ident must be -1")
	}
	if FindIdentOffset("Config2 Config", "Config") != 8 {
		t.Fatal("must skip identifier suffixes")
	}
}
