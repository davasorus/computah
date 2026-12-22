//go:build !windows

package agent

import (
	"os/exec"
	"syscall"
)

// killProcessTree terminates the process group started for cmd. The direct
// child and every descendant in its group receive SIGKILL.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// terminateMCPCommand waits for the MCP SDK to close its stdio session, then
// kills any surviving child processes. CommandTransport signals only the
// direct child during its shutdown path.
func terminateMCPCommand(cmd *exec.Cmd) {
	killProcessTree(cmd)
}
