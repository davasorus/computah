package file

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootRead(t *testing.T) {
	root := Root{Path: t.TempDir()}
	if err := os.WriteFile(filepath.Join(root.Path, "a.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := root.Read("a.txt", 2, 1); got != "(lines 2-2 of 4)\ntwo" {
		t.Fatalf("Read window = %q", got)
	}
	if got := root.Read("a.txt", 99, 1); !strings.Contains(got, "beyond end") {
		t.Fatalf("Read offset error = %q", got)
	}
	if got := root.Read("../outside", 0, 0); !strings.HasPrefix(got, "ERROR:") {
		t.Fatalf("Read escape = %q", got)
	}
}

func TestRootListDir(t *testing.T) {
	root := Root{Path: t.TempDir()}
	if err := os.Mkdir(filepath.Join(root.Path, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root.Path, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := root.ListDir(".")
	if got != "a.txt\nsub/\n" {
		t.Fatalf("ListDir = %q", got)
	}
	if got := (Root{Path: t.TempDir()}).ListDir("."); got != "(empty directory)" {
		t.Fatalf("empty ListDir = %q", got)
	}
}

func TestRootGlobAndTree(t *testing.T) {
	root := Root{Path: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(root.Path, "src", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root.Path, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"src/a.go", "src/b.txt", "src/sub/c.go", ".git/ignored.go"} {
		if err := os.WriteFile(filepath.Join(root.Path, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	glob := root.Glob("*.go", ".")
	if !strings.Contains(glob, filepath.Join("src", "a.go")) ||
		!strings.Contains(glob, filepath.Join("src", "sub", "c.go")) {
		t.Fatalf("Glob missing matches: %q", glob)
	}
	if strings.Contains(glob, ".git") || strings.Contains(glob, "b.txt") {
		t.Fatalf("Glob returned excluded entries: %q", glob)
	}
	if got := root.Glob("", "."); got != "ERROR: pattern must not be empty" {
		t.Fatalf("empty glob = %q", got)
	}
	tree := root.Tree(".", 3)
	for _, want := range []string{"src/", "a.go", "b.txt", "sub/", "c.go", ".git/ …(skipped)"} {
		if !strings.Contains(tree, want) {
			t.Errorf("Tree missing %q:\n%s", want, tree)
		}
	}
}

func TestRootRejectsEscape(t *testing.T) {
	root := Root{Path: t.TempDir()}
	for name, got := range map[string]string{
		"list": root.ListDir(".."),
		"glob": root.Glob("*", ".."),
		"tree": root.Tree("..", 2),
	} {
		if !strings.HasPrefix(got, "ERROR:") {
			t.Errorf("%s escape = %q", name, got)
		}
	}
}
