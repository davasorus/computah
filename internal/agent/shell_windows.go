//go:build windows

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var (
	resolvedShell     string
	resolvedShellOnce sync.Once
)

// shellCommand uses Git Bash on Windows. The bash.exe on PATH can be the WSL
// launcher, which does not understand Windows paths and starts a different
// filesystem environment. Commands use -c: login profiles are read once by
// the environment capture, not for every command.
func shellCommand(command string) (string, []string) {
	return shellCommandWithArgs(command, "-c")
}

// loginShellCommand is shellCommand with a login shell. It is used only to
// capture the environment once.
func loginShellCommand(command string) (string, []string) {
	return shellCommandWithArgs(command, "-lc")
}

func shellCommandWithArgs(command, flag string) (string, []string) {
	resolvedShellOnce.Do(func() {
		resolvedShell = findGitBash()
	})
	return resolvedShell, []string{flag, command}
}

func findGitBash() string {
	var candidates []string
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
		base := os.Getenv(env)
		if base == "" {
			continue
		}
		if env == "LocalAppData" {
			candidates = append(candidates, filepath.Join(base, "Programs", "Git", "bin", "bash.exe"))
			continue
		}
		candidates = append(candidates, filepath.Join(base, "Git", "bin", "bash.exe"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if path, err := exec.LookPath("bash.exe"); err == nil && !isWSLLauncher(path) {
		return path
	}
	// Keep the failure visible through normal command execution if Git Bash
	// is not installed. The returned name also preserves Unix-like behavior
	// for callers that install a compatible bash elsewhere on PATH.
	return "bash"
}

func isWSLLauncher(path string) bool {
	path = strings.ToLower(filepath.Clean(path))
	systemRoot := strings.ToLower(filepath.Clean(os.Getenv("SystemRoot")))
	if systemRoot != "." && systemRoot != "" {
		if strings.HasPrefix(path, filepath.Join(systemRoot, "system32")+string(os.PathSeparator)) ||
			strings.HasPrefix(path, filepath.Join(systemRoot, "sysnative")+string(os.PathSeparator)) {
			return true
		}
	}
	return strings.Contains(path, `\windowsapps\`)
}
