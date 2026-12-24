package agent

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const helperProcessEnv = "GO_WANT_HELPER_PROCESS"

func helperProcessArgs(mode string, args ...string) []string {
	return append([]string{os.Args[0], "-test.run=^TestHelperProcess$", "--", mode}, args...)
}

// setHelperProcessEnv makes the test binary act as a small cross-platform
// subprocess fixture. It avoids a dependency on bash, sleep, echo, or other
// Unix utilities in process lifecycle tests.
func setHelperProcessEnv(t *testing.T) {
	t.Helper()
	t.Setenv(helperProcessEnv, "1")
}

// TestHelperProcess is not a test. It is the entry point for child processes
// started by the process lifecycle tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperProcessEnv) != "1" {
		return
	}
	args := os.Args
	for i, arg := range args {
		if arg == "--" {
			args = args[i+1:]
			break
		}
	}
	if len(args) == 0 {
		os.Exit(2)
	}
	switch args[0] {
	case "echo":
		fmt.Print(joinHelperArgs(args[1:]))
		os.Exit(0)
	case "cat":
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "write":
		if len(args) < 3 {
			os.Exit(2)
		}
		if err := os.MkdirAll(filepath.Dir(args[1]), 0o755); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(args[1], []byte(args[2]), 0o600); err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	case "exit":
		code := 0
		if len(args) > 1 {
			code, _ = strconv.Atoi(args[1])
		}
		os.Exit(code)
	case "sleep":
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "mcpblock":
		// MCP handshake fixture: create a descendant, report both pids,
		// then never answer the protocol. This exercises shutdown during
		// the initial stdio connect.
		child := exec.Command(os.Args[0], helperProcessArgs("sleep")...)
		child.Env = os.Environ()
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if path := os.Getenv("MCP_BLOCK_CHILD_PID_FILE"); path != "" {
			if err := os.WriteFile(path, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
				_ = child.Process.Kill()
				os.Exit(4)
			}
		}
		if path := os.Getenv("MCP_BLOCK_PID_FILE"); path != "" {
			if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
				_ = child.Process.Kill()
				os.Exit(5)
			}
		}
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "spawn":
		if len(args) < 2 {
			os.Exit(2)
		}
		child := exec.Command(os.Args[0], helperProcessArgs("sleep")...)
		child.Env = os.Environ()
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(args[1], []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = child.Process.Kill()
			os.Exit(4)
		}
		_ = child.Wait()
		os.Exit(0)
	case "mcpserver":
		// This mode speaks JSON-RPC on stdout; the test framework's PASS
		// line would corrupt the protocol stream.
		runMCPServerHelper(args[1:])
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func joinHelperArgs(args []string) string {
	out := ""
	for i, arg := range args {
		if i > 0 {
			out += " "
		}
		out += arg
	}
	return out
}
