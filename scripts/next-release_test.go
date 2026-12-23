package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNextReleaseReportsNoBump(t *testing.T) {
	for _, tc := range []struct {
		name   string
		commit string
	}{
		{name: "ci", commit: "ci(release): update workflow"},
		{name: "docs", commit: "docs: update guide"},
		{name: "chore", commit: "chore: tidy dependencies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			git(t, dir, "init")
			git(t, dir, "config", "user.email", "test@example.com")
			git(t, dir, "config", "user.name", "Test")
			write(t, dir, "README.md", "initial\n")
			git(t, dir, "add", "README.md")
			git(t, dir, "commit", "-m", "chore: initial")
			git(t, dir, "tag", "v0.7.1")
			write(t, dir, "README.md", "changed\n")
			git(t, dir, "add", "README.md")
			git(t, dir, "commit", "-m", tc.commit)

			out := runNextRelease(t, dir, "--dry-run")
			for _, want := range []string{
				"current=v0.7.1",
				"next=v0.7.1",
				"bump=none",
				"skip=true",
				"dry_run=1",
				"no release-worthy commits",
				tc.commit,
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("output missing %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestNextReleaseReportsSquashAndMergeCommits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		commits []string
		want    string
	}{
		{name: "squash", commits: []string{"feat(release): add dry run"}, want: "bump=minor"},
		{name: "normal merge", commits: []string{"chore: prepare", "fix(release): preserve tag"}, want: "bump=patch"},
		{name: "breaking", commits: []string{"feat!: change CLI"}, want: "bump=major"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			git(t, dir, "init")
			git(t, dir, "config", "user.email", "test@example.com")
			git(t, dir, "config", "user.name", "Test")
			write(t, dir, "README.md", "initial\n")
			git(t, dir, "add", "README.md")
			git(t, dir, "commit", "-m", "chore: initial")
			git(t, dir, "tag", "v0.7.1")
			for i, msg := range tc.commits {
				write(t, dir, "README.md", strings.Repeat("changed\n", i+1))
				git(t, dir, "add", "README.md")
				git(t, dir, "commit", "-m", msg)
			}
			out := runNextRelease(t, dir, "--dry-run")
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output missing %q:\n%s", tc.want, out)
			}
			if !strings.Contains(out, "skip=false") || !strings.Contains(out, "dry_run=1") {
				t.Fatalf("dry run must report the proposal and dry-run mode:\n%s", out)
			}
			out = runNextRelease(t, dir)
			if !strings.Contains(out, "skip=false") {
				t.Fatalf("normal run should propose release:\n%s", out)
			}
			out = runNextRelease(t, dir)
			if !strings.Contains(out, "skip=false") {
				t.Fatalf("normal run should propose release:\n%s", out)
			}
		})
	}
}

func TestNextReleaseReportsBreakingFooter(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "config", "user.name", "Test")
	write(t, dir, "README.md", "initial\n")
	git(t, dir, "add", "README.md")
	git(t, dir, "commit", "-m", "chore: initial")
	git(t, dir, "tag", "v0.7.1")
	write(t, dir, "README.md", "changed\n")
	git(t, dir, "add", "README.md")
	git(t, dir, "commit", "-m", "fix: remove old flag", "-m", "BREAKING CHANGE: old flag is gone")

	out := runNextRelease(t, dir, "--dry-run")
	for _, want := range []string{"bump=major", "next=v1.0.0", "svu: ", "fix: remove old flag", "dry run"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func runNextRelease(t *testing.T, dir string, args ...string) string {
	t.Helper()
	script, err := filepath.Abs("next-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("next-release.sh failed: %v\n%s", err, out)
	}
	return string(out)
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
