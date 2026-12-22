//go:build !windows

package agent

// shellCommand returns the platform shell invocation for a command line.
func shellCommand(command string) (string, []string) {
	return "bash", []string{"-lc", command}
}
