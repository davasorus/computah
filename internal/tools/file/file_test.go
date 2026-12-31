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
		"list":   root.ListDir(".."),
		"glob":   root.Glob("*", ".."),
		"search": root.Search("needle", "..", nil),
		"tree":   root.Tree("..", 2),
	} {
		if !strings.HasPrefix(got, "ERROR:") {
			t.Errorf("%s escape = %q", name, got)
		}
	}
}

func TestRootSearch(t *testing.T) {
	root := Root{Path: t.TempDir()}
	outside := t.TempDir()
	for name, body := range map[string]string{
		"src/hit.txt":    "first needle here\n",
		"src/other.txt":  "second needle here\n",
		"src/skip.txt":   "nothing to find\n",
		"src/binary.dat": "\x00needle\n",
		"node_modules/x": "needle in dependency\n",
	} {
		path := filepath.Join(root.Path, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP-SECRET-MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root.Path, "src", "linked.txt")); err != nil {
		t.Logf("symlink unavailable: %v", err)
	}
	got := root.Search("needle", ".", nil)
	if !strings.Contains(got, "hit.txt:1: first needle here") {
		t.Fatalf("Search missing text match: %q", got)
	}
	for _, unwanted := range []string{"skip.txt", "binary.dat", "node_modules", "linked.txt", "outside", "TOP-SECRET-MARKER"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("Search returned %q: %q", unwanted, got)
		}
	}
	if got := root.Search("[", ".", nil); !strings.HasPrefix(got, "ERROR: invalid regex:") {
		t.Fatalf("invalid regex = %q", got)
	}
	included := root.Search("needle", ".", func(path string) bool {
		return filepath.Base(path) == "other.txt"
	})
	if !strings.Contains(included, "other.txt") || strings.Contains(included, "hit.txt") {
		t.Fatalf("Include filter did not restrict results: %q", included)
	}
}
