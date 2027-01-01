package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupStoreIsSessionScoped(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	path := filepath.Join(root, "shared.txt")
	if err := os.WriteFile(path, []byte("ORIGINAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := &Sandbox{Root: root}
	if _, err := first.Backup(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("second session"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := &Sandbox{Root: root}
	if _, err := second.Backup(path); err != nil {
		t.Fatal(err)
	}
	firstData, _, ok, err := first.BackupData(path)
	if err != nil || !ok || string(firstData) != "ORIGINAL" {
		t.Fatalf("first session backup = %q, ok=%v, err=%v", firstData, ok, err)
	}
	secondData, _, ok, err := second.BackupData(path)
	if err != nil || !ok || string(secondData) != "second session" {
		t.Fatalf("second session backup = %q, ok=%v, err=%v", secondData, ok, err)
	}
}

func TestRestoreFromBackupRejectsUnmodifiedPath(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	path := filepath.Join(root, "untouched.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: root}
	if err := sb.RestoreFromBackup(path); err == nil {
		t.Fatal("restore must reject a path outside this session's ledger")
	}
}

func TestSessionStoreBackupIDIsStableAndRotates(t *testing.T) {
	setTestHome(t, t.TempDir())
	st := newTestSessionStore(t, t.TempDir())
	first := st.BackupSessionID()
	if first == "" || first != st.BackupSessionID() {
		t.Fatalf("backup session id is not stable: %q", first)
	}
	st.Rotate()
	if second := st.BackupSessionID(); second == first {
		t.Fatalf("rotate must create a new backup namespace: %q", second)
	}
}

func TestBackupIndexIsWritten(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	path := filepath.Join(root, "indexed.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: root}
	if _, err := sb.Backup(path); err != nil {
		t.Fatal(err)
	}
	idx, err := sb.backupStoreForSession()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(idx.Dir(), "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []backupEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("index is invalid JSON: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("index entries = %+v", entries)
	}
	// The index can hold the long form of a Windows short path.
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(entries[0].Path)
	if err != nil || !os.SameFile(want, got) {
		t.Fatalf("index path = %q, want %q (err=%v)", entries[0].Path, path, err)
	}
}

func TestStageCommitFilesUsesLedgerForUntracked(t *testing.T) {
	requireGit(t)
	root := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Commit the tracked fixture first so the working change is a tracked
	// modification, while .env and session files remain untracked.
	gitRun(root, "add", "tracked.txt")
	gitRun(root, "commit", "-qm", "test: seed")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("changed again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "session.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := false
	ok, err := stageCommitFiles(root, []string{filepath.Join(root, "session.go")}, func(string) (string, bool) {
		asked = true
		return "y", true
	})
	if err != nil || !ok {
		t.Fatalf("stageCommitFiles: ok=%v err=%v", ok, err)
	}
	if !asked {
		t.Fatal("untracked ledger files must require confirmation")
	}
	staged, _ := gitRead(root, "diff", "--cached", "--name-only")
	if !strings.Contains(staged, "session.go") {
		t.Fatalf("session file was not staged:\n%s", staged)
	}
	if strings.Contains(staged, ".env") {
		t.Fatalf(".env must never be staged implicitly:\n%s", staged)
	}
}

func TestStageCommitFilesDeclinesUntracked(t *testing.T) {
	requireGit(t)
	root := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(root, "session.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err := stageCommitFiles(root, []string{filepath.Join(root, "session.go")}, func(string) (string, bool) {
		return "n", true
	})
	if err != nil || !ok {
		t.Fatalf("stageCommitFiles: ok=%v err=%v", ok, err)
	}
	staged, _ := gitRead(root, "diff", "--cached", "--name-only")
	if strings.TrimSpace(staged) != "" {
		t.Fatalf("declined untracked file must stay unstaged:\n%s", staged)
	}
}
