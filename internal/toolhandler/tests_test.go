package toolhandler

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeTestOperations struct {
	refusal string
	result  TestRunResult
	parsed  string
	calls   []string
	ctx     context.Context
	display string
	pattern string
	tails   []int
}

func (f *fakeTestOperations) Authorize(ctx context.Context, display string) string {
	f.calls = append(f.calls, "authorize")
	f.ctx = ctx
	f.display = display
	return f.refusal
}

func (f *fakeTestOperations) Run(ctx context.Context, pattern string) TestRunResult {
	f.calls = append(f.calls, "run")
	f.ctx = ctx
	f.pattern = pattern
	return f.result
}

func (f *fakeTestOperations) ParseFailures(output string) string {
	f.calls = append(f.calls, "parse")
	return f.parsed
}

func (f *fakeTestOperations) Tail(output string, limit int) string {
	f.calls = append(f.calls, "tail")
	f.tails = append(f.tails, limit)
	if len(output) <= limit {
		return output
	}
	return "...[truncated]\n" + output[len(output)-limit:]
}

func TestTestHandlerRejectsUnsafePathBeforeApproval(t *testing.T) {
	ops := &fakeTestOperations{}
	h := NewTestHandler(ops)
	got := h.RunTests(context.Background(), "internal/agent -run=TestX")
	want := `ERROR: invalid test path "internal/agent -run=TestX": whitespace is not allowed`
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("calls = %v, want no host effects", ops.calls)
	}
}

func TestTestHandlerReturnsApprovalRefusal(t *testing.T) {
	ops := &fakeTestOperations{refusal: "User declined to run this command."}
	h := NewTestHandler(ops)
	got := h.RunTests(context.Background(), "internal/agent")
	if got != ops.refusal {
		t.Fatalf("result = %q", got)
	}
	if ops.display != "go test ./internal/agent" {
		t.Fatalf("display = %q", ops.display)
	}
	if strings.Join(ops.calls, "|") != "authorize" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestTestHandlerSuccess(t *testing.T) {
	ops := &fakeTestOperations{}
	h := NewTestHandler(ops)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")
	got := h.RunTests(ctx, " internal/agent ")
	want := "OK: `go test ./internal/agent` passed — no test failures."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if ops.ctx != ctx {
		t.Fatal("turn context was not propagated")
	}
	if ops.pattern != "./internal/agent" {
		t.Fatalf("pattern = %q", ops.pattern)
	}
	if strings.Join(ops.calls, "|") != "authorize|run" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestTestHandlerProcessError(t *testing.T) {
	ops := &fakeTestOperations{result: TestRunResult{
		Output: "partial output",
		Code:   -1,
		Err:    errors.New("go executable not found"),
	}}
	h := NewTestHandler(ops)
	got := h.RunTests(context.Background(), "")
	want := "ERROR running tests: go executable not found\npartial output"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(ops.tails, []int{2048}) {
		t.Fatalf("tail limits = %v", ops.tails)
	}
}

func TestTestHandlerDistillsFailures(t *testing.T) {
	output := "--- FAIL: TestExample (0.00s)\n    example_test.go:42: bad result\n"
	ops := &fakeTestOperations{
		result: TestRunResult{Output: output, Code: 1},
		parsed: "1 test(s) failed: TestExample",
	}
	h := NewTestHandler(ops)
	got := h.RunTests(context.Background(), "")
	want := "`go test ./...` failed (exit 1).\n1 test(s) failed: TestExample\nFull output tail:\n" + output
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if strings.Join(ops.calls, "|") != "authorize|run|parse|tail" {
		t.Fatalf("calls = %v", ops.calls)
	}
	if !reflect.DeepEqual(ops.tails, []int{2048}) {
		t.Fatalf("tail limits = %v", ops.tails)
	}
}

func TestTestHandlerRawFailureTail(t *testing.T) {
	ops := &fakeTestOperations{result: TestRunResult{Output: "module error", Code: 1}}
	h := NewTestHandler(ops)
	got := h.RunTests(context.Background(), "")
	want := "`go test ./...` failed (exit 1). Output tail:\nmodule error"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(ops.tails, []int{4096}) {
		t.Fatalf("tail limits = %v", ops.tails)
	}
}

func TestTestPatternArg(t *testing.T) {
	tests := map[string]string{
		"":                 "./...",
		"   ":              "./...",
		"internal/agent":   "./internal/agent",
		"./internal/core":  "./internal/core",
		"/abs/path":        "/abs/path",
		"  internal/web  ": "./internal/web",
	}
	for input, want := range tests {
		if got := TestPattern(input); got != want {
			t.Errorf("TestPattern(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestTestPatternArgRejectsInjection(t *testing.T) {
	bad := []string{
		"./...; touch /tmp/pwned",
		"./internal/agent -run=TestX",
		"-run=TestX",
		"-exec=evil",
		"./pkg\t./other",
		"./pkg\n./other",
		"$(touch /tmp/pwned)",
		"`touch /tmp/pwned`",
	}
	for _, input := range bad {
		if got, err := TestPatternArg(input); err == nil {
			t.Errorf("TestPatternArg(%q) = %q, want rejection", input, got)
		}
	}
	good := map[string]string{
		"":               "./...",
		"internal/agent": "./internal/agent",
		"./...":          "./...",
	}
	for input, want := range good {
		got, err := TestPatternArg(input)
		if err != nil || got != want {
			t.Errorf("TestPatternArg(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
}
