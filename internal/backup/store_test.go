package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestStoreKeepsFirstVersionPerSession(t *testing.T) {
	testHome(t)
	root := t.TempDir()
	path := filepath.Join(root, "shared.txt")
	if err := os.WriteFile(path, []byte("ORIGINAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := For(root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Record(path, []byte("ORIGINAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Record(path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := For(root, "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Record(path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	firstData, _, ok, err := first.Lookup(path)
	if err != nil || !ok || string(firstData) != "ORIGINAL" {
		t.Fatalf("first backup = %q, ok=%v, err=%v", firstData, ok, err)
	}
	secondData, _, ok, err := second.Lookup(path)
	if err != nil || !ok || string(secondData) != "changed" {
		t.Fatalf("second backup = %q, ok=%v, err=%v", secondData, ok, err)
	}
}

func TestStoreIndexIsWritten(t *testing.T) {
	home := testHome(t)
	root := t.TempDir()
	path := filepath.Join(root, "indexed.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := For(root, "session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Record(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(store.Dir(), "index.json")
	data, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("index is invalid JSON: %v", err)
	}
	if len(entries) != 1 || entries[0]["path"] != path {
		t.Fatalf("index entries = %+v", entries)
	}
	if !strings.HasPrefix(indexPath, filepath.Join(home, ".agent", "backups")) {
		t.Fatalf("index path escaped backup root: %q", indexPath)
	}
}

func TestStorePreservesMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not preserved on Windows")
	}
	testHome(t)
	root := t.TempDir()
	path := filepath.Join(root, "tool.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	store, err := For(root, "session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Record(path, []byte("#!/bin/sh\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, mode, ok, err := store.Lookup(path)
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	if mode.Perm() != 0o750 {
		t.Fatalf("mode = %o, want 750", mode.Perm())
	}
	backupPath, ok := store.PathFor(path)
	if !ok {
		t.Fatal("backup path not indexed")
	}
	if got := store.DisplayPath(backupPath); !strings.HasPrefix(got, "~/.agent/backups/") {
		t.Fatalf("display path = %q", got)
	}
}

func TestWriteAtomicRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional privileges on Windows")
	}
	testHome(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(link, []byte("changed"), 0o600); err == nil {
		t.Fatal("atomic write accepted a symlink target")
	}
	if got, _ := os.ReadFile(outside); string(got) != "safe" {
		t.Fatalf("symlink target changed: %q", got)
	}
}

func TestNewSessionIDIsDistinct(t *testing.T) {
	first := NewSessionID()
	second := NewSessionID()
	if first == "" || second == "" || first == second {
		t.Fatalf("session IDs = %q, %q", first, second)
	}
}
