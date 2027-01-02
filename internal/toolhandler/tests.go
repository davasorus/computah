package toolhandler

import (
	"context"
	"fmt"
	"strings"
)

// TestRunResult is the host's process result. The host owns authorization,
// process execution, timeout policy, and the environment.
type TestRunResult struct {
	Output string
	Code   int
	Err    error
}

// TestOperations are the host-owned approval and execution effects.
type TestOperations interface {
	Authorize(ctx context.Context, display string) string
	Run(ctx context.Context, pattern string) TestRunResult
	ParseFailures(output string) string
	Tail(output string, limit int) string
}

// TestHandler coordinates one test run. It has no process, runtime, session,
// approval, or presentation state.
type TestHandler struct {
	ops TestOperations
}

// NewTestHandler returns a stateless test-run coordinator.
func NewTestHandler(ops TestOperations) TestHandler {
	return TestHandler{ops: ops}
}

// RunTests validates the model-supplied package path, then delegates approval
// and execution to the host and formats the result.
func (h TestHandler) RunTests(ctx context.Context, path string) string {
	pattern, err := TestPatternArg(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	display := "go test " + pattern
	if refusal := h.ops.Authorize(ctx, display); refusal != "" {
		return refusal
	}
	result := h.ops.Run(ctx, pattern)
	if result.Err != nil {
		return "ERROR running tests: " + result.Err.Error() + "\n" + h.ops.Tail(result.Output, 2048)
	}
	if result.Code == 0 {
		return "OK: `" + display + "` passed — no test failures."
	}
	feedback := fmt.Sprintf("`%s` failed (exit %d).", display, result.Code)
	if parsed := h.ops.ParseFailures(result.Output); parsed != "" {
		return feedback + "\n" + parsed + "\nFull output tail:\n" + h.ops.Tail(result.Output, 2048)
	}
	return feedback + " Output tail:\n" + h.ops.Tail(result.Output, 4096)
}

// TestPatternArg validates a model-supplied package path and returns one argv
// element for go test. It rejects whitespace and option-like values so the path
// cannot smuggle extra flags or arguments.
func TestPatternArg(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("invalid test path %q: must not start with '-'", path)
	}
	if strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return "", fmt.Errorf("invalid test path %q: whitespace is not allowed", path)
	}
	pattern := TestPattern(trimmed)
	if strings.HasPrefix(pattern, "-") {
		return "", fmt.Errorf("invalid test path %q: must not start with '-'", path)
	}
	return pattern, nil
}

// TestPattern normalizes a user/model-supplied path into a go test package
// pattern: empty means the whole module, a bare relative directory is rooted
// at the workdir, and a qualified pattern passes through.
func TestPattern(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "./..."
	}
	if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "/") {
		return path
	}
	return "./" + path
}
