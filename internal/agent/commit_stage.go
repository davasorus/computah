package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

// untrackedLedgerFiles returns only untracked files that this session's
// mutation ledger recorded. Other untracked files (for example .env) must
// never be staged implicitly.
func untrackedLedgerFiles(root string, modified []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, path := range modified {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		listed, err := gitRead(root, "ls-files", "--others", "--exclude-standard", "--", rel)
		if err != nil {
			continue
		}
		if strings.TrimSpace(listed) != "" {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// stageCommitFiles stages tracked changes and only those untracked files that
// this session created or modified. It asks before staging an untracked file.
// Returns false when the user cancels the commit.
func stageCommitFiles(root string, modified []string, ask func(string) (string, bool)) (bool, error) {
	return stageCommitFilesWith(askFunc(ask), root, modified)
}

// stageCommitFilesWith is the Interactor form used by the shared registry.
func stageCommitFilesWith(in Interactor, root string, modified []string) (bool, error) {
	if out, err := gitRun(root, "add", "-u"); err != nil {
		return false, fmt.Errorf("git add -u: %s", out)
	}
	untracked := untrackedLedgerFiles(root, modified)
	if len(untracked) == 0 {
		return true, nil
	}
	core.EmitStatus("untracked files modified this session:")
	for _, path := range untracked {
		core.EmitStatus("  " + core.LogSafe(path))
	}
	ans, ok := in.Text(context.Background(), "stage these untracked files? [y/N] ")
	if !ok || (strings.ToLower(strings.TrimSpace(ans)) != "y" && strings.ToLower(strings.TrimSpace(ans)) != "yes") {
		core.EmitStatus("(untracked files left unstaged)")
		return true, nil
	}
	args := append([]string{"add", "--"}, untracked...)
	if out, err := gitRun(root, args...); err != nil {
		return false, fmt.Errorf("git add: %s", out)
	}
	return true, nil
}

// askFunc adapts a legacy askLine-style function to the Interactor interface.
type askFunc func(string) (string, bool)

func (f askFunc) Text(_ context.Context, prompt string) (string, bool) { return f(prompt) }
func (f askFunc) Confirm(ctx context.Context, prompt string) bool {
	ans, ok := f.Text(ctx, prompt)
	return ok && (strings.ToLower(strings.TrimSpace(ans)) == "y" || strings.ToLower(strings.TrimSpace(ans)) == "yes")
}
func (f askFunc) Choose(context.Context, string, []string) (int, bool) {
	return -1, false
}
