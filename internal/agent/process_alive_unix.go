//go:build !windows

package agent

import "syscall"

// processAlive reports whether pid still exists. Signal 0 performs existence
// and permission checks without delivering a signal.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
