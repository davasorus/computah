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
				"dry run",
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
		merge   bool
		want    string
	}{
		{name: "squash", commits: []string{"feat(release): add dry run"}, want: "bump=minor"},
		{name: "normal merge", commits: []string{"fix(release): preserve tag"}, merge: true, want: "bump=patch"},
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
			if tc.merge {
				git(t, dir, "checkout", "-b", "fix/release-tag")
				for i, msg := range tc.commits {
					write(t, dir, "README.md", strings.Repeat("branch change\n", i+1))
					git(t, dir, "add", "README.md")
					git(t, dir, "commit", "-m", msg)
				}
				git(t, dir, "checkout", "-")
				git(t, dir, "commit", "--allow-empty", "-m", "chore: prepare merge")
				git(t, dir, "merge", "--no-ff", "fix/release-tag", "-m", "Merge pull request #1 from fix/release-tag")
			} else {
				for i, msg := range tc.commits {
					write(t, dir, "README.md", strings.Repeat("changed\n", i+1))
					git(t, dir, "add", "README.md")
					git(t, dir, "commit", "-m", msg)
				}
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
	bin := filepath.Join(dir, ".test-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "svu"), []byte(testSvu), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("next-release.sh failed: %v\n%s", err, out)
	}
	return string(out)
}

// testSvu supplies the subset of svu v3.4.4 used by next-release.sh. Keep the
// tests independent of tools installed on the CI runner. The release workflow
// still installs and exercises the pinned svu binary.
const testSvu = `#!/usr/bin/env bash
set -euo pipefail

current() {
  git describe --tags --abbrev=0 --match 'v*' 2>/dev/null || printf 'v0.0.0\n'
}

if [[ "${1:-}" == "current" ]]; then
  current
  exit 0
fi
if [[ "${1:-}" != "next" ]]; then
  echo "unsupported svu invocation" >&2
  exit 2
fi

cur="$(current)"
if tag="$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null)"; then
  range="${tag}..HEAD"
else
  range="HEAD"
fi

best=0
trigger=""
trigger_subject=""
breaking_re='^[a-z]+(\([^)]*\))?!:'
feat_re='^feat(\([^)]*\))?:'
fix_re='^fix(\([^)]*\))?:'
while IFS= read -r sha; do
  [[ -n "$sha" ]] || continue
  subject="$(git show -s --format=%s "$sha")"
  body="$(git show -s --format=%b "$sha")"
  priority=0
  if [[ "$subject" =~ $breaking_re ]] || printf '%s\n' "$body" | grep -qE '^BREAKING[ -]CHANGE:'; then
    priority=3
  elif [[ "$subject" =~ $feat_re ]]; then
    priority=2
  elif [[ "$subject" =~ $fix_re ]]; then
    priority=1
  fi
  if (( priority > best )); then
    best=$priority
    trigger="$sha"
    trigger_subject="$subject"
  fi
done < <(git log --no-merges --format=%H "$range")

core="${cur#v}"
IFS=. read -r major minor patch <<<"$core"
kind=""
case "$best" in
  1) patch=$((patch + 1)); kind=patch ;;
  2) minor=$((minor + 1)); patch=0; kind=minor ;;
  3) major=$((major + 1)); minor=0; patch=0; kind=major ;;
esac
next="v${major}.${minor}.${patch}"

if [[ "${2:-}" == "--verbose" && -n "$trigger" ]]; then
  printf 'found %s change: %s %s\n' "$kind" "$trigger" "$trigger_subject"
fi
printf '%s\n' "$next"
`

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
