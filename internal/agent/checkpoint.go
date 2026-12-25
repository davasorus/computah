// Git checkpointing — repo-level protection where .bak is file-level.
//
// Before every model turn, `git stash create` snapshots the working tree
// into an unreferenced commit WITHOUT touching the worktree or the stash
// list — the cheapest possible checkpoint. /rewind restores any turn's
// state with `git checkout <hash> -- .`.
//
// Honest limitations, stated because they matter: `git stash create` only
// records TRACKED files, so a brand-new untracked file the model created
// after a checkpoint is not deleted by rewinding (its content is simply not
// managed); and the snapshot commits are unreferenced, so git gc can
// eventually collect them — checkpoints are session-scale protection, not
// history. /commit is the durable path, and its message generation enforces
// the Conventional Commits standard the system prompt already mandates.
package agent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/core"
)

func gitRun(root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager"}, args...)...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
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

func inGitRepo(root string) bool {
	r := ExecGitReadResult(root, "rev-parse", "--is-inside-work-tree")
	return r.OK() && strings.TrimSpace(r.Output) == "true"
}

// parseGitObjectID extracts a full object ID from command output that may
// also contain Git warnings (for example, CRLF conversion notices on
// Windows). Only a complete hexadecimal object ID is accepted.
func parseGitObjectID(out string) string {
	for _, field := range strings.Fields(out) {
		if len(field) != 40 && len(field) != 64 {
			continue
		}
		valid := true
		for _, r := range field {
			if !isHexDigit(r) {
				valid = false
				break
			}
		}
		if valid {
			return field
		}
	}
	return ""
}

func isHexDigit(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}

// commitAndResetCheckpoints implements /commit: the model writes the
// Conventional Commits message from the actual diff; you approve; the
// harness commits. The checkpoint baseline resets only after a successful
// commit.
func commitAndResetCheckpoints(root string, modified []string, resetCheckpoints func()) {
	commitAndResetCheckpointsWith(terminalInteractor{}, root, modified, resetCheckpoints)
}

// commitAndResetCheckpointsWith runs the commit flow through a frontend
// interactor. The model writes a Conventional Commits message from the diff;
// the user approves; the harness commits.
func commitAndResetCheckpointsWith(in Interactor, root string, modified []string, resetCheckpoints func()) {
	if !inGitRepo(root) {
		core.EmitStatus("not a git repository")
		return
	}
	status, _ := gitRead(root, "status", "--porcelain")
	if status == "" {
		core.EmitStatus("working tree clean — nothing to commit")
		return
	}
	diff, _ := gitRead(root, "diff", "HEAD")
	if len(diff) > 20*1024 {
		diff = diff[:20*1024] + "\n...[diff truncated for message generation]"
	}
	core.EmitStatusC(cDim, "  (generating commit message from the diff)")
	msgs := []Message{
		{Role: "system", Content: promptCommitSystem()},
		{Role: "user", Content: "Changed files:\n" + status + "\n\nDiff:\n" + diff},
	}
	// Direct call, no tools: use an isolated plan policy so the pure-text
	// request cannot inherit state from a concurrent turn.
	reply, _, _, err := streamChatWithPolicy(runtimeBaseURL(), auxModelFor(), msgs, turnPolicy{plan: true})
	if err != nil {
		core.EmitError("message generation failed: " + err.Error())
		return
	}
	commitMsg := strings.TrimSpace(strings.Trim(strings.TrimSpace(reply.Content), "`"))
	if commitMsg == "" {
		core.EmitStatus("model produced no message — write it yourself with !git commit")
		return
	}
	core.EmitStatusC(cDim, "  proposed commit message:\n"+commitMsg)
	ans, ok := in.Text(context.Background(), "commit staged changes with this message? [y/N/edit] ")
	if !ok {
		return
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
	case "edit":
		newMsg, nok := in.Text(context.Background(), "subject line: ")
		if !nok || strings.TrimSpace(newMsg) == "" {
			core.EmitStatus("(cancelled)")
			return
		}
		commitMsg = strings.TrimSpace(newMsg)
	default:
		core.EmitStatus("(cancelled)")
		return
	}
	if ok, err := stageCommitFilesWith(in, root, modified); !ok || err != nil {
		if err != nil {
			core.EmitError(err.Error())
		}
		return
	}
	cmd := exec.Command("git", "commit", "-F", "-")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(commitMsg)
	out, err := cmd.CombinedOutput()
	core.EmitStatus(strings.TrimSpace(string(out)))
	if err == nil {
		resetCheckpoints()
	}
}
