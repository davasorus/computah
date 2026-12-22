package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecArgvNoShell confirms ExecArgv does not interpret shell metacharacters:
// an argument containing "; touch X" is passed verbatim to the program, not run.
func TestExecArgvNoShell(t *testing.T) {
	dir := t.TempDir()
	setHelperProcessEnv(t)
	argv := helperProcessArgs("echo", "hello; touch "+filepath.Join(dir, "PWNED"))
	out, code, err := ExecArgv(dir, argv[0], argv[1:]...)
	if err != nil {
		t.Fatalf("helper echo failed: %v", err)
	}
	if code != 0 {
		t.Errorf("helper echo exit code %d", code)
	}
	sentinel := filepath.Join(dir, "PWNED")
	if _, statErr := os.Stat(sentinel); statErr == nil {
		t.Fatal("ExecArgv shell-interpreted its argument (sentinel created)")
	}
	if !strings.Contains(out, "hello; touch") {
		t.Errorf("expected literal argument in output, got %q", out)
	}
}

// TestExecArgvExitCode confirms a non-zero exit is reported as a code, not an error.
func TestExecArgvExitCode(t *testing.T) {
	setHelperProcessEnv(t)
	argv := helperProcessArgs("exit", "7")
	out, code, err := ExecArgv(t.TempDir(), argv[0], argv[1:]...)
	if err != nil {
		t.Errorf("non-zero exit should not be a Go error, got %v", err)
	}
	if code != 7 {
		t.Errorf("exit code = %d, want 7", code)
	}
	_ = out
}
