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

func TestExecGitReadResultRejectsNonRepo(t *testing.T) {
	requireGit(t)
	r := ExecGitReadResult(t.TempDir(), "rev-parse", "--abbrev-ref", "HEAD")
	if r.OK() {
		t.Fatal("non-repository Git read must not be OK")
	}
	if r.ExitCode == 0 {
		t.Fatalf("non-repository exit code = 0, want non-zero: %+v", r)
	}
}

func TestGitReadOutputIsBounded(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	large := filepath.Join(dir, "large.txt")
	line := strings.Repeat("x", 1000) + "\n"
	var b strings.Builder
	for b.Len() < 200*1024 {
		b.WriteString(line)
	}
	if err := os.WriteFile(large, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(dir, "add", "large.txt")
	gitRun(dir, "commit", "-qm", "test: add large file")
	r := ExecGitReadResult(dir, "log", "-p", "--max-count=1")
	if !r.OK() {
		t.Fatalf("git log failed: %+v", r)
	}
	if len(r.Output) > 100*1024+200 {
		t.Fatalf("git read output is not bounded: %d bytes", len(r.Output))
	}
}
