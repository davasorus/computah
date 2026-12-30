package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func TestGitContextEmptyOutsideRepository(t *testing.T) {
	requireGit(t)
	if got := gitContext(t.TempDir()); got != "" {
		t.Fatalf("non-repository must have empty git context, got %q", got)
	}
}

func TestGitContextReportsBranchAndDirty(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := gitContext(dir)
	if got == "" || !strings.Contains(got, "branch") || !strings.Contains(got, "uncommitted") {
		t.Fatalf("git context missing branch or dirty state: %q", got)
	}
}

func TestGitAutoApprovalUsesGitxParser(t *testing.T) {
	for _, in := range []string{
		"git status --short",
		"git diff --stat",
		"git log --pretty=format:'%h %s'",
		"git stash list",
	} {
		if !gitAutoApproved(in) || !builtinAutoApproved(in) {
			t.Errorf("safe Git read was not auto-approved: %q", in)
		}
	}
	for _, in := range []string{
		"git status; touch /tmp/pwned",
		"git diff --output=/tmp/pwned",
		"git diff --no-index /dev/null /etc/passwd",
		"git blame --contents /etc/passwd -- /dev/null",
		"git stash pop",
		"git push",
	} {
		if gitAutoApproved(in) || builtinAutoApproved(in) {
			t.Errorf("unsafe Git command was auto-approved: %q", in)
		}
	}
}
