//go:build !windows

package agent

// shellCommand returns the platform shell invocation for a command line.
// Commands use -c: login profiles are read once by the environment capture,
// not for every command.
func shellCommand(command string) (string, []string) {
	return "bash", []string{"-c", command}
}

// loginShellCommand returns a shell invocation that reads login profiles.
// It is used only to capture the environment once.
func loginShellCommand(command string) (string, []string) {
	return "bash", []string{"-lc", command}
}
