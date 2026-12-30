// Git read execution compatibility wrappers. The implementation lives in
// internal/gitx; the agent retains its exported API and runtime-owned timeout
// and cancellation context.
package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/gitx"
	"github.com/davasorus/computah/internal/policy"
)

// GitResult is a completed Git read. Callers must check OK before using the
// output; a non-zero exit is normal Git behavior, not a Go error.
type GitResult = gitx.Result

// ExecGitReadResult is ExecGitRead with a single result value so exit status
// cannot be mistaken for success.
func ExecGitReadResult(dir string, args ...string) GitResult {
	return ExecGitReadResultContext(RuntimeContext(), dir, args...)
}

// ExecGitReadResultContext is ExecGitReadResult with the caller's operation
// context.
func ExecGitReadResultContext(parent context.Context, dir string, args ...string) GitResult {
	ctx, cancel := operationContextFrom(parent, commandTimeout)
	defer cancel()
	return gitx.ReadResult(ctx, dir, args...)
}

// ExecGitRead runs a Git read and returns its output, exit code, and process
// error. Prefer ExecGitReadResult in new code so the exit code is checked.
func ExecGitRead(dir string, args ...string) (string, int, error) {
	r := ExecGitReadResult(dir, args...)
	return r.Output, r.ExitCode, r.Err
}

// ExecGitReadContext is ExecGitRead with the caller's operation context.
func ExecGitReadContext(ctx context.Context, dir string, args ...string) (string, int, error) {
	r := ExecGitReadResultContext(ctx, dir, args...)
	return r.Output, r.ExitCode, r.Err
}

func parseGitReadArgv(command string) ([]string, bool) {
	return gitx.ParseReadArgv(command)
}

func parseGitObjectID(out string) string {
	return gitx.ParseObjectID(out)
}

// gitRead is the hardened path for checkpoint/eval read commands. Checkpoints
// still use gitRun directly because they intentionally write the object
// database and need the user's normal Git config (user.name/email, gpg).
func gitRead(root string, args ...string) (string, error) {
	r := ExecGitReadResult(root, args...)
	if !r.OK() {
		if r.Err != nil {
			return strings.TrimSpace(r.Output), r.Err
		}
		return strings.TrimSpace(r.Output), fmt.Errorf("git %s: exit %d", strings.Join(args, " "), r.ExitCode)
	}
	return strings.TrimSpace(r.Output), nil
}

func gitRun(root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return gitx.Run(ctx, root, args...)
}

func inGitRepo(root string) bool {
	ctx, cancel := operationContextFrom(RuntimeContext(), commandTimeout)
	defer cancel()
	return gitx.InRepo(ctx, root)
}

func splitShellWords(s string) ([]string, bool) {
	return policy.SplitShellWords(s)
}
