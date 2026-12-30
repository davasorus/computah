//go:build !windows

package gitx

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the command in its own process group and wires Cancel to
// SIGKILL the whole group.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // negative pid = whole group
	}
}
