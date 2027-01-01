package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchFilesSkipsGitignoredAndGeneratedFiles(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+root)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "ignored.txt\n.env\n*.bak\n")
	write("tracked.txt", "needle in tracked file\n")
	write("ignored.txt", "needle in ignored file\n")
	write(".env", "needle in secret env file\n")
	write("notes.bak", "needle in backup file\n")
	write("untracked.txt", "needle in ordinary untracked file\n")
	run("add", ".gitignore", "tracked.txt")
	run("commit", "-qm", "initial")

	sb := &Sandbox{Root: root}
	out := sb.Execute("search_files", map[string]any{"pattern": "needle"})
	for _, want := range []string{"tracked.txt", "untracked.txt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("search must include %s:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"ignored.txt", ".env", "notes.bak"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("search must skip %s:\n%s", unwanted, out)
		}
	}
}
