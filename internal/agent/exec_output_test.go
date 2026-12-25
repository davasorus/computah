package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestExecRunSeparatesStdoutAndStderr exercises the real one-shot entry point:
// only the final assistant answer may reach the answer writer.
func TestExecRunSeparatesStdoutAndStderr(t *testing.T) {
	stdout, stderr, code := runExecHelper(t, "text", false)
	if code != 0 {
		t.Fatalf("exit code = %d; stderr=%q", code, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "final answer" {
		t.Fatalf("stdout = %q, want only final answer", got)
	}
	if strings.Contains(stdout, "session saved") || strings.Contains(stdout, "tip:") {
		t.Fatalf("diagnostic leaked to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "session saved") {
		t.Fatalf("session status missing from stderr: %q", stderr)
	}
}

func TestExecRunJSONOutput(t *testing.T) {
	stdout, stderr, code := runExecHelper(t, "json", true)
	if code != 0 {
		t.Fatalf("exit code = %d; stderr=%q", code, stderr)
	}
	var got ExecOutput
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("invalid json output %q: %v", stdout, err)
	}
	if got.Answer != "json answer" || got.ExitCode != 0 {
		t.Fatalf("json = %+v", got)
	}
	if got.Session == "" {
		t.Fatalf("json output must name the session: %+v", got)
	}
	if got.Model != "test-model" {
		t.Fatalf("model = %q, want test-model", got.Model)
	}
	if stderr != "" {
		t.Fatalf("quiet exec wrote diagnostics: %q", stderr)
	}
}

func TestExecOutputRejectsUnknownFormat(t *testing.T) {
	var out bytes.Buffer
	if err := writeExecOutput(&out, "yaml", ExecOutput{}); err == nil {
		t.Fatal("unknown output format must fail")
	}
}

// TestExecHelperProcess is not a normal unit test. The parent starts the test
// binary as a clean process so Run's process-scoped startup cannot mutate the
// test suite's globals or race tests that run in parallel.
func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("COMPUTAH_EXEC_HELPER") != "1" {
		return
	}
	code := Run(Options{
		URL:            os.Getenv("COMPUTAH_EXEC_URL"),
		Model:          "test-model",
		Prompt:         "say hi",
		PositionalRoot: os.Getenv("COMPUTAH_EXEC_ROOT"),
		Output:         os.Stdout,
		ErrorOutput:    os.Stderr,
		ExecOutput:     os.Getenv("COMPUTAH_EXEC_FORMAT"),
		ExecQuiet:      os.Getenv("COMPUTAH_EXEC_QUIET") == "1",
	})
	os.Exit(code)
}

func runExecHelper(t *testing.T, format string, quiet bool) (string, string, int) {
	t.Helper()
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	answers := []string{"final answer"}
	if format == "json" {
		answers[0] = "json answer"
	}
	srv := scriptedModelServer(t, answers)
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecHelperProcess$")
	cmd.Env = append(os.Environ(),
		"COMPUTAH_EXEC_HELPER=1",
		"COMPUTAH_EXEC_URL="+srv.URL,
		"COMPUTAH_EXEC_ROOT="+root,
		"COMPUTAH_EXEC_FORMAT="+format,
		"COMPUTAH_EXEC_QUIET="+map[bool]string{true: "1", false: "0"}[quiet],
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run helper: %v", err)
	}
	return stdout.String(), stderr.String(), exitErr.ExitCode()
}
