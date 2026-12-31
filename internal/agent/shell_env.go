// Shell environment capture for command execution.
//
// The default login mode runs the user's login shell once, captures the
// resulting environment, and reuses it for every child process. This keeps
// PATH and tool settings from login profiles without executing the profile
// for every command. The inherit mode keeps the environment that started
// Computah and is available for profiles that cannot be replayed safely.
package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// ShellEnvLogin and ShellEnvInherit are the supported shell_env modes.
const (
	ShellEnvLogin   = "login"
	ShellEnvInherit = "inherit"
)

const (
	shellEnvCaptureTimeout = 10 * time.Second
	shellEnvMaxBytes       = 256 * 1024
	shellEnvMarker         = "\n__COMPUTAH_ENV_CAPTURE_7f3a9c__"
)

var shellEnvCapture struct {
	sync.Mutex
	cond     *sync.Cond
	env      []string
	err      error
	done     bool
	inflight bool
}

var shellEnvWarnOnce sync.Once

func init() {
	shellEnvCapture.cond = sync.NewCond(&shellEnvCapture.Mutex)
}

// commandEnvironment returns the environment for a child process. The
// login-shell environment is captured once on first use, then reused. The
// result also removes COMPUTAH_API_KEY and COMPUTAH_DASH_TOKEN so secrets
// cannot reach a model-proposed command or an MCP server.
func commandEnvironment() []string {
	return commandEnvironmentFor(DefaultRuntime())
}

// commandEnvironmentFor is commandEnvironment for one Runtime.
func commandEnvironmentFor(rt *Runtime) []string {
	mode := ShellEnvLogin
	if rt != nil {
		mode = rt.ShellEnv()
	}
	if mode != ShellEnvInherit {
		if env, err := loginShellEnvironment(); err == nil {
			return filterCommandEnvironment(mergeShellEnvironment(env, os.Environ()))
		} else {
			shellEnvWarnOnce.Do(func() {
				emitLineC(cYellow, "  ⚠ shell environment capture failed; using the process environment: "+core.LogSafe(err.Error()))
			})
		}
	}
	return filterCommandEnvironment(os.Environ())
}

// mergeShellEnvironment overlays variables that exist only in the current
// process environment. Login-shell values win for keys the profile set,
// matching a login shell's own precedence. This keeps test and embedding
// environments usable when they add a variable after the first capture.
func mergeShellEnvironment(captured, current []string) []string {
	seen := make(map[string]bool, len(captured))
	for _, entry := range captured {
		key, _, _ := strings.Cut(entry, "=")
		seen[strings.ToUpper(key)] = true
	}
	merged := append([]string(nil), captured...)
	for _, entry := range current {
		key, _, _ := strings.Cut(entry, "=")
		if !seen[strings.ToUpper(key)] {
			merged = append(merged, entry)
		}
	}
	sort.Strings(merged)
	return merged
}

func filterCommandEnvironment(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "COMPUTAH_API_KEY", "COMPUTAH_DASH_TOKEN":
			continue
		}
		out = append(out, entry)
	}
	return out
}

// loginShellEnvironment captures the login-shell environment once. The
// shell prints a marker before NUL-separated name/value pairs. Profiles can
// print their own output; the marker keeps that noise out of the result.
func loginShellEnvironment() ([]string, error) {
	shellEnvCapture.Lock()
	for shellEnvCapture.inflight {
		shellEnvCapture.cond.Wait()
	}
	if shellEnvCapture.done {
		env, err := shellEnvCapture.env, shellEnvCapture.err
		shellEnvCapture.Unlock()
		return env, err
	}
	shellEnvCapture.inflight = true
	shellEnvCapture.Unlock()

	env, err := captureLoginShellEnvironment()

	shellEnvCapture.Lock()
	shellEnvCapture.env, shellEnvCapture.err = env, err
	shellEnvCapture.done = true
	shellEnvCapture.inflight = false
	shellEnvCapture.cond.Broadcast()
	shellEnvCapture.Unlock()
	return env, err
}

func captureLoginShellEnvironment() ([]string, error) {
	ctx, cancel := operationContextFrom(context.Background(), shellEnvCaptureTimeout)
	defer cancel()
	shell, args := loginShellCommand(loginEnvironmentCommand())
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader("")
	var out boundedBuffer
	out.limit = shellEnvMaxBytes
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("run login shell: %w", err)
	}
	return parseCapturedEnvironment(out.Bytes())
}

func loginEnvironmentCommand() string {
	// compgen -e is a bash builtin and lists exported names. The marker and
	// NUL separators preserve newlines and '=' inside values. The script is
	// deliberately small: a user profile may still produce arbitrary output.
	return `printf '` + shellEnvMarker + `\0'; ` +
		`while IFS= read -r name; do printf '%s=%s\0' "$name" "${!name}"; done < <(compgen -e)`
}

func parseCapturedEnvironment(data []byte) ([]string, error) {
	marker := append([]byte(shellEnvMarker), 0)
	idx := bytes.LastIndex(data, marker)
	if idx < 0 {
		return nil, fmt.Errorf("login shell did not return an environment capture")
	}
	data = data[idx+len(marker):]
	var env []string
	seen := make(map[string]bool)
	for _, entry := range bytes.Split(data, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		key, _, ok := strings.Cut(string(entry), "=")
		if !ok || !validEnvName(key) || seen[key] {
			continue
		}
		seen[key] = true
		env = append(env, string(entry))
	}
	if len(env) == 0 {
		return nil, fmt.Errorf("login shell returned an empty environment")
	}
	sort.Strings(env)
	return env, nil
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// boundedBuffer keeps only the last limit bytes. A login profile can print
// arbitrary output before the capture, so the cap prevents memory exhaustion.
type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	_, _ = b.buf.Write(p)
	if b.limit > 0 && b.buf.Len() > b.limit {
		trim := b.buf.Len() - b.limit
		_, _ = io.CopyN(io.Discard, &b.buf, int64(trim))
	}
	return n, nil
}

func (b *boundedBuffer) Bytes() []byte { return b.buf.Bytes() }

func resetShellEnvironmentForTest() {
	shellEnvCapture.Lock()
	shellEnvCapture.env = nil
	shellEnvCapture.err = nil
	shellEnvCapture.done = false
	shellEnvCapture.Unlock()
	shellEnvWarnOnce = sync.Once{}
}
