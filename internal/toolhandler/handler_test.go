package toolhandler

import (
	"context"
	"reflect"
	"testing"
)

type fakeArgs map[string]any

func (a fakeArgs) Str(key string) string {
	value, _ := a[key].(string)
	return value
}

func (a fakeArgs) Num(key string) int {
	value, _ := a[key].(float64)
	return int(value)
}

func (a fakeArgs) Bool(key string) bool {
	value, _ := a[key].(bool)
	return value
}

func (fakeArgs) Context() context.Context { return context.Background() }

type recordedCall struct {
	op   string
	args []any
	ctx  context.Context
}

type fakeFileOperations struct {
	calls []recordedCall
}

func (f *fakeFileOperations) Read(path string, offset, limit int) string {
	f.calls = append(f.calls, recordedCall{op: "read", args: []any{path, offset, limit}})
	return "read result"
}

func (f *fakeFileOperations) ListDir(path string) string {
	f.calls = append(f.calls, recordedCall{op: "list", args: []any{path}})
	return "list result"
}

func (f *fakeFileOperations) Glob(pattern, path string) string {
	f.calls = append(f.calls, recordedCall{op: "glob", args: []any{pattern, path}})
	return "glob result"
}

func (f *fakeFileOperations) Tree(path string, depth int) string {
	f.calls = append(f.calls, recordedCall{op: "tree", args: []any{path, depth}})
	return "tree result"
}

func (f *fakeFileOperations) Search(ctx context.Context, pattern, path string) string {
	f.calls = append(f.calls, recordedCall{op: "search", args: []any{pattern, path}, ctx: ctx})
	return "search result"
}

func TestFileHandlerDelegatesToOperations(t *testing.T) {
	ops := &fakeFileOperations{}
	h := NewFileHandler(ops)

	tests := []struct {
		name string
		got  string
		want string
	}{
		{"read", h.ReadFile(fakeArgs{"path": "a.txt", "offset": float64(2), "limit": float64(3)}), "read result"},
		{"list", h.ListDir(fakeArgs{"path": "src"}), "list result"},
		{"glob", h.Glob(fakeArgs{"pattern": "*.go", "path": "src"}), "glob result"},
		{"tree", h.Tree(fakeArgs{"path": "src", "depth": float64(2)}), "tree result"},
		{"search", h.SearchFiles(fakeArgs{"pattern": "needle", "path": "src"}), "search result"},
	}
	for _, test := range tests {
		if test.got != test.want {
			t.Errorf("%s result = %q, want %q", test.name, test.got, test.want)
		}
	}

	want := []recordedCall{
		{op: "read", args: []any{"a.txt", 2, 3}},
		{op: "list", args: []any{"src"}},
		{op: "glob", args: []any{"*.go", "src"}},
		{op: "tree", args: []any{"src", 2}},
		{op: "search", args: []any{"needle", "src"}},
	}
	if len(ops.calls) != len(want) {
		t.Fatalf("calls = %d, want %d", len(ops.calls), len(want))
	}
	for i, call := range ops.calls {
		if call.op != want[i].op || !reflect.DeepEqual(call.args, want[i].args) {
			t.Errorf("call %d = %#v, want %#v", i, call, want[i])
		}
	}
}

func TestSearchFilesPassesTurnContext(t *testing.T) {
	ops := &fakeFileOperations{}
	h := NewFileHandler(ops)
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "turn")
	h.SearchFiles(contextArgs{
		ctx:    ctx,
		values: fakeArgs{"pattern": "needle"},
	})

	if len(ops.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(ops.calls))
	}
	if got := ops.calls[0].ctx.Value(contextKey{}); got != "turn" {
		t.Fatalf("search context value = %v, want turn", got)
	}
}

type contextArgs struct {
	ctx    context.Context
	values fakeArgs
}

func (a contextArgs) Str(key string) string    { return a.values.Str(key) }
func (a contextArgs) Num(key string) int       { return a.values.Num(key) }
func (a contextArgs) Bool(key string) bool     { return a.values.Bool(key) }
func (a contextArgs) Context() context.Context { return a.ctx }
