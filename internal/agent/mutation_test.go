package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestApplyMutationsRollsBackPriorWrites(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.go")
	second := filepath.Join(dir, "second.go")
	if err := os.WriteFile(first, []byte("first original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("second original\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldWrite := mutationWrite
	defer func() { mutationWrite = oldWrite }()
	calls := 0
	mutationWrite = func(path string, data []byte, mode os.FileMode) error {
		calls++
		if calls == 2 {
			return errors.New("injected write failure")
		}
		return writeAtomicMode(path, data, mode)
	}

	sb := &Sandbox{Root: dir}
	err := sb.ApplyMutations([]SandboxMutation{
		{Path: first, Data: []byte("first changed\n")},
		{Path: second, Data: []byte("second changed\n")},
	})
	if err == nil {
		t.Fatal("expected the injected write failure")
	}
	for path, want := range map[string]string{
		first:  "first original\n",
		second: "second original\n",
	} {
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != want {
			t.Fatalf("%s was not rolled back: got %q, want %q", path, got, want)
		}
	}
	if sb.ModifiedCount() != 0 {
		t.Fatalf("failed transaction must not record mutations: %v", sb.ModifiedFiles())
	}
}

func TestApplyMutationsRejectsSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional privileges on Windows")
	}
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.txt")
	link := filepath.Join(dir, "link.txt")
	if err := os.WriteFile(victim, []byte("safe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: dir}
	err := sb.ApplyMutations([]SandboxMutation{{Path: link, Data: []byte("changed\n")}})
	if err == nil {
		t.Fatal("expected symlink mutation to fail")
	}
	got, readErr := os.ReadFile(victim)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != "safe\n" {
		t.Fatalf("symlink target changed: %q", got)
	}
}

func TestBackupPreservesMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not preserved on Windows")
	}
	dir := t.TempDir()
	setTestHome(t, t.TempDir())
	path := filepath.Join(dir, "tool.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: dir}
	existed, err := sb.Backup(path)
	if err != nil {
		t.Fatal(err)
	}
	if !existed {
		t.Fatal("existing file must be reported as backed up")
	}
	_, mode, ok, err := sb.BackupData(path)
	if err != nil || !ok {
		t.Fatalf("backup data: ok=%v err=%v", ok, err)
	}
	if got := mode.Perm(); got != 0o750 {
		t.Fatalf("backup mode = %o, want 750", got)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("repository-local .bak must not be created: %v", err)
	}
}

func TestMutationLedgerConcurrentAndCanonical(t *testing.T) {
	dir := t.TempDir()
	sb := &Sandbox{Root: dir}
	abs := filepath.Join(dir, "same.go")
	sb.RecordMutation(abs, abs, "alias.go", "alias.go")
	if got := sb.ModifiedCount(); got != 2 {
		t.Fatalf("modified count = %d, want 2 (%v)", got, sb.ModifiedFiles())
	}

	const workers = 20
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			sb.RecordMutation("shared.go")
		}()
	}
	wg.Wait()
	if sb.ModifiedCount() != 3 {
		t.Fatalf("concurrent mutation ledger must deduplicate: %v", sb.ModifiedFiles())
	}
}

func TestValidateMutationPathSymlinkContainment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional privileges on Windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("safe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "inside.txt")
	if err := os.WriteFile(inside, []byte("inside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideLink := filepath.Join(root, "outside-link")
	if err := os.Symlink(victim, outsideLink); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(root, "inside-link")
	if err := os.Symlink(inside, insideLink); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: root}

	if _, _, err := sb.ValidateMutationPath(outsideLink); err == nil {
		t.Fatal("ValidateMutationPath accepted an escaping symlink")
	}
	got, _, err := sb.ValidateMutationPath(insideLink)
	if err != nil {
		t.Fatalf("ValidateMutationPath rejected a contained symlink: %v", err)
	}
	want, err := filepath.EvalSymlinks(inside)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("contained symlink canonical target = %q, want %q", got, want)
	}
}

func TestRestoreFromBackupRejectsSymlinkTargetAndBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional privileges on Windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("victim\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("current\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+".bak", []byte("backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "target-link.txt")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: root}
	if err := sb.RestoreFromBackup(link); err == nil {
		t.Fatal("RestoreFromBackup accepted a symlink target")
	}
	if got, _ := os.ReadFile(victim); string(got) != "victim\n" {
		t.Fatalf("symlink target was modified through restore: %q", got)
	}

	if err := os.Remove(target + ".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, target+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := sb.RestoreFromBackup(target); err == nil {
		t.Fatal("RestoreFromBackup accepted a symlink backup")
	}
	if got, _ := os.ReadFile(target); string(got) != "current\n" {
		t.Fatalf("target changed through a symlink backup: %q", got)
	}
}

func TestApplyUnifiedDiffWritesAllFilesAndBackups(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, t.TempDir())
	a := filepath.Join(dir, "a.go")
	b := filepath.Join(dir, "b.go")
	if err := os.WriteFile(a, []byte("package p\n\nfunc Old() {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("package p\n\nvar _ = Old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch := []byte(`diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,3 +1,3 @@
 package p
 
-func Old() {}
+func New() {}
diff --git a/b.go b/b.go
--- a/b.go
+++ b/b.go
@@ -1,3 +1,3 @@
 package p
 
-var _ = Old
+var _ = New
`)
	sb := &Sandbox{Root: dir}
	paths, err := sb.ApplyUnifiedDiff(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("changed paths = %v, want 2", paths)
	}
	for path, want := range map[string]string{a: "New", b: "New"} {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s missing %q:\n%s", path, want, data)
		}
		if _, _, existed, err := sb.BackupData(path); err != nil || !existed {
			t.Fatalf("missing backup for %s: existed=%v err=%v", path, existed, err)
		}
		if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
			t.Fatalf("repository-local .bak must not be created for %s: %v", path, err)
		}
	}
	if got := sb.ModifiedCount(); got != 2 {
		t.Fatalf("modified count = %d, want 2", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(a)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o640 {
			t.Fatalf("mode = %o, want 640", got)
		}
	}
}

func TestApplyUnifiedDiffRejectsEscapedPath(t *testing.T) {
	dir := t.TempDir()
	inside := filepath.Join(dir, "inside.go")
	if err := os.WriteFile(inside, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := []byte(`--- a/../escape.go
+++ b/../escape.go
@@ -1 +1 @@
-old
+new
`)
	sb := &Sandbox{Root: dir}
	if _, err := sb.ApplyUnifiedDiff(patch); err == nil {
		t.Fatal("expected an escaped diff path to be rejected")
	}
}

func TestApplyUnifiedDiffAddsNewline(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, t.TempDir())
	path := filepath.Join(dir, "a.go")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := []byte(`--- a/a.go
+++ b/a.go
@@ -1 +1 @@
-old
\ No newline at end of file
+new
`)
	sb := &Sandbox{Root: dir}
	if _, err := sb.ApplyUnifiedDiff(patch); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new\n" {
		t.Fatalf("content = %q, want %q", got, "new\n")
	}
}
