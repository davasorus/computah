package core

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConfinePathSymlinkMatrix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional privileges on Windows")
	}
	base := t.TempDir()
	canonBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "inside.txt"), []byte("inside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(base, "file-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "dir-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), filepath.Join(base, "dangling-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "inside.txt"), filepath.Join(base, "inside-link")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "ordinary file", path: "inside.txt"},
		{name: "new file", path: "new/deep/file.txt"},
		{name: "symlink file outside", path: "file-link", wantErr: true},
		{name: "symlink dir outside", path: "dir-link/secret.txt", wantErr: true},
		{name: "new file under symlink dir", path: "dir-link/new.txt", wantErr: true},
		{name: "traversal through symlink", path: "dir-link/../secret.txt"},
		{name: "symlink file inside", path: "inside-link"},
		{name: "dangling symlink", path: "dangling-link"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ConfinePath(base, tc.path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ConfinePath(%q) = %q, want escape rejection", tc.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ConfinePath(%q): %v", tc.path, err)
			}
			rel, relErr := filepath.Rel(canonBase, got)
			if relErr != nil || rel == ".." || filepath.IsAbs(rel) {
				t.Fatalf("ConfinePath(%q) escaped base: %q", tc.path, got)
			}
		})
	}
}

func FuzzConfinePathDoesNotPanic(f *testing.F) {
	for _, seed := range []string{
		"", "file.txt", "../escape", "../../etc/passwd", "a/b/c",
		"\x00", ".../...//file", "/absolute/path", "unicode-日本語",
	} {
		f.Add(seed)
	}
	base := f.TempDir()
	f.Fuzz(func(t *testing.T, p string) {
		got, err := ConfinePath(base, p)
		if err != nil {
			return
		}
		canonBase, err := filepath.EvalSymlinks(base)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(canonBase, got)
		if err != nil || rel == ".." || filepath.IsAbs(rel) {
			t.Fatalf("ConfinePath(%q) escaped base: %q (rel %q, err %v)", p, got, rel, err)
		}
	})
}
