//go:build !windows

package agent

// windowsShellCommand keeps the historical helper name to make the shared
// lifecycle tests readable. POSIX uses a shell that backgrounds a child, writes
// its pid, and waits.
func windowsShellCommand(pidFile string) []string {
	return []string{"sh", "-c", "sleep 30 & echo $! > \"$1\"; wait", "sh", pidFile}
}
