//go:build windows

package agent

import "syscall"

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
	waitTimeout                    = 0x00000102
)

// processAlive reports whether pid still exists and has not exited. Windows
// has no signal-0 probe, so inspect the process handle and exit status.
func processAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)

	event, err := syscall.WaitForSingleObject(h, 0)
	if err == nil && event != waitTimeout {
		return false
	}
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
