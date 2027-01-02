package toolhandler

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type gitArgs struct {
	values map[string]string
	nums   map[string]int
	ctx    context.Context
}

func (a gitArgs) Str(key string) string { return a.values[key] }
func (a gitArgs) Num(key string) int    { return a.nums[key] }
func (a gitArgs) Bool(string) bool      { return false }
func (a gitArgs) Context() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

type fakeGitOperations struct {
	resolved    string
	resolveErr  error
	logResult   GitResult
	blameResult GitResult
	showResult  GitResult
	calls       []string
	ctx         context.Context
	path        string
	count       int
	start       int
	end         int
	ref         string
}

func (f *fakeGitOperations) ResolvePath(ctx context.Context, path string) (string, error) {
	f.calls = append(f.calls, "resolve")
	f.ctx = ctx
	f.path = path
	return f.resolved, f.resolveErr
}

func (f *fakeGitOperations) Log(ctx context.Context, path string, count int) GitResult {
	f.calls = append(f.calls, "log")
	f.ctx = ctx
	f.path = path
	f.count = count
	return f.logResult
}

func (f *fakeGitOperations) Blame(ctx context.Context, path string, start, end int) GitResult {
	f.calls = append(f.calls, "blame")
	f.ctx = ctx
	f.path = path
	f.start = start
	f.end = end
	return f.blameResult
}

func (f *fakeGitOperations) Show(ctx context.Context, ref string) GitResult {
	f.calls = append(f.calls, "show")
	f.ctx = ctx
	f.ref = ref
	return f.showResult
}

func TestGitHandlerLogConfinesPathAndDelegates(t *testing.T) {
	ops := &fakeGitOperations{
		resolved:  "/work/internal",
		logResult: GitResult{Output: "'abc\x1fSean\x1f2026-01-01\x1fsubject\x1e'"},
	}
	h := NewGitHandler(ops)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")
	args := gitArgs{
		values: map[string]string{"path": "internal"},
		nums:   map[string]int{"count": 25},
		ctx:    ctx,
	}

	got := h.Log(args)
	if !strings.Contains(got, "abc  2026-01-01  Sean  subject") {
		t.Fatalf("result = %q", got)
	}
	if ops.ctx != ctx {
		t.Fatal("turn context was not propagated")
	}
	if ops.path != "/work/internal" || ops.count != 25 {
		t.Fatalf("log args = path %q count %d", ops.path, ops.count)
	}
	if strings.Join(ops.calls, "|") != "resolve|log" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestGitHandlerLogWithoutPathSkipsResolve(t *testing.T) {
	ops := &fakeGitOperations{}
	h := NewGitHandler(ops)
	h.Log(gitArgs{values: map[string]string{"path": "  "}})
	if strings.Join(ops.calls, "|") != "log" {
		t.Fatalf("calls = %v", ops.calls)
	}
	if ops.path != "" {
		t.Fatalf("path = %q", ops.path)
	}
}

func TestGitHandlerLogResolveFailure(t *testing.T) {
	ops := &fakeGitOperations{resolveErr: errors.New("path escapes root")}
	h := NewGitHandler(ops)
	got := h.Log(gitArgs{values: map[string]string{"path": "../secret"}})
	if got != "ERROR: path escapes root" {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "resolve" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestGitHandlerLogResultErrors(t *testing.T) {
	tests := []struct {
		name   string
		result GitResult
		want   string
	}{
		{
			name:   "process error",
			result: GitResult{Output: "partial", Err: errors.New("git not found")},
			want:   "ERROR running git log: git not found\npartial",
		},
		{
			name:   "nonzero exit",
			result: GitResult{Output: "not a repo", Code: 128},
			want:   "git log failed (exit 128):\nnot a repo",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ops := &fakeGitOperations{logResult: test.result}
			h := NewGitHandler(ops)
			if got := h.Log(gitArgs{}); got != test.want {
				t.Fatalf("result = %q, want %q", got, test.want)
			}
		})
	}
}

func TestGitHandlerBlameValidation(t *testing.T) {
	ops := &fakeGitOperations{}
	h := NewGitHandler(ops)
	if got := h.Blame(gitArgs{values: map[string]string{"file": "  "}}); got != "ERROR: file is required" {
		t.Fatalf("result = %q", got)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestGitHandlerBlameResolveFailure(t *testing.T) {
	ops := &fakeGitOperations{resolveErr: errors.New("bad path")}
	h := NewGitHandler(ops)
	got := h.Blame(gitArgs{values: map[string]string{"file": "../secret"}})
	if got != "ERROR: bad path" {
		t.Fatalf("result = %q", got)
	}
	if ops.path != "../secret" {
		t.Fatalf("path = %q", ops.path)
	}
}

func TestGitHandlerBlameDelegatesRangeAndUsesDisplayPath(t *testing.T) {
	ops := &fakeGitOperations{
		resolved:    "/work/main.go",
		blameResult: GitResult{Output: "abc (Sean 2026-01-01 1) package main\n"},
	}
	h := NewGitHandler(ops)
	args := gitArgs{
		values: map[string]string{"file": "main.go"},
		nums:   map[string]int{"start_line": 3, "end_line": 9},
	}
	got := h.Blame(args)
	if !strings.HasPrefix(got, "git blame for main.go:\n") {
		t.Fatalf("result = %q", got)
	}
	if ops.path != "/work/main.go" || ops.start != 3 || ops.end != 9 {
		t.Fatalf("blame args = path %q start %d end %d", ops.path, ops.start, ops.end)
	}
}

func TestGitHandlerBlameEmptyOutput(t *testing.T) {
	ops := &fakeGitOperations{resolved: "/work/untracked.go"}
	h := NewGitHandler(ops)
	got := h.Blame(gitArgs{values: map[string]string{"file": "untracked.go"}})
	if got != "No blame output (file may be untracked or empty)." {
		t.Fatalf("result = %q", got)
	}
}

func TestGitHandlerShowDefaultsAndGuardsRef(t *testing.T) {
	ops := &fakeGitOperations{showResult: GitResult{Output: "commit abc\n"}}
	h := NewGitHandler(ops)

	h.Show(gitArgs{})
	if ops.ref != "HEAD" {
		t.Fatalf("default ref = %q", ops.ref)
	}

	for _, bad := range []string{"-p", "--help", "--output=/tmp/x", " -x "} {
		ops.calls = nil
		got := h.Show(gitArgs{values: map[string]string{"ref": bad}})
		if got != "ERROR: invalid ref (must not start with '-')" {
			t.Fatalf("ref %q result = %q", bad, got)
		}
		if len(ops.calls) != 0 {
			t.Fatalf("ref %q calls = %v", bad, ops.calls)
		}
	}
}

func TestGitHandlerShowDelegatesRefAndFormats(t *testing.T) {
	ops := &fakeGitOperations{showResult: GitResult{Output: "commit abc\n\n    subject\n"}}
	h := NewGitHandler(ops)
	got := h.Show(gitArgs{values: map[string]string{"ref": "HEAD~2"}})
	want := "git show HEAD~2:\ncommit abc\n\n    subject"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if ops.ref != "HEAD~2" {
		t.Fatalf("ref = %q", ops.ref)
	}
	if strings.Join(ops.calls, "|") != "show" {
		t.Fatalf("calls = %v", ops.calls)
	}
}
