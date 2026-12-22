//go:build windows

package agent

import (
	"os/exec"
	"strconv"
)

// setProcessGroup wires Cancel to terminate the whole process tree on
// timeout/shutdown. Windows has no POSIX process groups, so taskkill /T walks
// the live tree, then falls back to the direct child.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		killProcessTree(cmd)
		return nil
	}
}

// killProcessTree terminates cmd's descendants and the direct child. It is
// also called from the runtime shutdown path.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	kill := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid))
	if err := kill.Run(); err != nil {
		_ = cmd.Process.Kill()
	}
}

func terminateMCPCommand(cmd *exec.Cmd) {
	killProcessTree(cmd)
}
