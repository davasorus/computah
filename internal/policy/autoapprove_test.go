package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinAutoApproved(t *testing.T) {
	gitReads := map[string]bool{
		"git status":          true,
		"git diff --stat":     true,
		"git stash list":      true,
		"git diff --output=x": false,
	}
	gitRead := func(cmd string) bool { return gitReads[cmd] }
	cases := []struct {
		cmd  string
		want bool
	}{
		{"git status", true},
		{"git diff --stat", true},
		{"git stash list", true},
		{"git diff --output=x", false},
		{"git difftool", false},
		{"git status && pwd", true},
		{"git status && rm -rf /", false},
		{"git status; rm -rf /", false},
		{"git status &", false},
		{"cat file > copy", false},
		{"cat $(pwd)/file", false},
		{"code .", true},
		{"code --install-extension ms", false},
		{"ls -la", true},
		{"tree -o /tmp/out src", false},
		{"file -m /tmp/magic main.go", false},
		{"go test ./...", false},
		{"echo hi", false},
		{"pwd", true},
	}
	for _, tc := range cases {
		if got := BuiltinAutoApproved(tc.cmd, gitRead); got != tc.want {
			t.Errorf("BuiltinAutoApproved(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
	if BuiltinAutoApproved("git status", nil) {
		t.Error("nil Git predicate must not approve Git commands")
	}
}

func TestAutoReadPathsSafe(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	protected := func(path string) bool { return filepath.Base(path) == ".env" }

	cases := []struct {
		cmd  string
		want bool
	}{
		{"cat inside.txt", true},
		{"cat ../" + filepath.Base(outside) + "/secret.txt", false},
		{"cat " + secret, false},
		{"cat .env", false},
		{"grep needle ./inside.txt", true},
		{"grep needle ../" + filepath.Base(outside) + "/secret.txt", false},
		{"grep -n String inside.txt", true},
		{"grep -n String ../" + filepath.Base(outside) + "/secret.txt", false},
		{"grep --file=" + secret + " inside.txt", false},
		{"ls -la", true},
		{"go test ./...", true},
	}
	for _, tc := range cases {
		if got := AutoReadPathsSafe(tc.cmd, root, protected); got != tc.want {
			t.Errorf("AutoReadPathsSafe(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestAutoReadPathsSafeRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if AutoReadPathsSafe("cat link.txt", root, nil) {
		t.Fatal("silent read must not follow a symlink outside the workspace")
	}
}
