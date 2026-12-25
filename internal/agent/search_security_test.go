package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSearchFilesDoesNotFollowSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET-MARKER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "leak.txt")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	sb := &Sandbox{Root: root}
	out := sb.Execute("search_files", map[string]any{"pattern": "TOP-SECRET"})
	if strings.Contains(out, "TOP-SECRET") || strings.Contains(out, "leak.txt") {
		t.Fatalf("search followed a symlink out of the sandbox: %q", out)
	}
}

func TestSearchFilesDoesNotFollowSymlinkDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP-SECRET-MARKER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked-dir")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	sb := &Sandbox{Root: root}
	out := sb.Execute("search_files", map[string]any{"pattern": "TOP-SECRET"})
	if strings.Contains(out, "TOP-SECRET") || strings.Contains(out, "linked-dir") {
		t.Fatalf("search followed a symlink directory out of the sandbox: %q", out)
	}
}

func TestSearchFilesReportsUnreadableSkipped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod cannot make a directory unreadable on Windows")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a-blocked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a-blocked", "secret.txt"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "z-open"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "z-open", "hit.txt"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "a-blocked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "a-blocked"), 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root can read directories with mode 000")
	}
	sb := &Sandbox{Root: root}
	out := sb.Execute("search_files", map[string]any{"pattern": "needle"})
	if !strings.Contains(out, "hit.txt") {
		t.Fatalf("search should continue past unreadable dir, got %q", out)
	}
	if !strings.Contains(out, "skipped") {
		t.Fatalf("search should report skipped paths, got %q", out)
	}
}

func TestGlobSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "outside.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "outside.go"), filepath.Join(root, "linked.go")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	sb := &Sandbox{Root: root}
	out := sb.Execute("glob", map[string]any{"pattern": "*.go"})
	if strings.Contains(out, "linked.go") {
		t.Fatalf("glob must not list escaping symlinks: %q", out)
	}
}
