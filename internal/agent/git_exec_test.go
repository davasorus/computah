package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func testGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestExecGitReadDisablesRepositoryHelpers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("test helpers use POSIX shell scripts")
	}
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "config", "user.name", "Test")
	testGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "tracked.txt")
	testGit(t, dir, "commit", "-qm", "initial")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "helper-ran")
	helper := filepath.Join(t.TempDir(), "helper.sh")
	script := "#!/bin/sh\necho ran >> '" + marker + "'\nexit 0\n"
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "config", "core.fsmonitor", "sh '"+helper+"'")
	testGit(t, dir, "config", "diff.external", "sh '"+helper+"'")
	testGit(t, dir, "config", "diff.evil.command", "sh '"+helper+"'")
	testGit(t, dir, "config", "diff.evil.textconv", "sh '"+helper+"'")
	testGit(t, dir, "config", "filter.evil.clean", "sh '"+helper+"'")
	testGit(t, dir, "config", "filter.evil.smudge", "sh '"+helper+"'")
	testGit(t, dir, "config", "filter.evil.process", "sh '"+helper+"'")
	testGit(t, dir, "config", "filter.evil.required", "true")
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt filter=evil diff=evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GIT_EXTERNAL_DIFF", "sh '"+helper+"'")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.fsmonitor")
	t.Setenv("GIT_CONFIG_VALUE_0", "sh '"+helper+"'")

	for _, args := range [][]string{
		{"status", "--short"},
		{"diff"},
		{"log", "--oneline"},
		{"show", "HEAD"},
		{"blame", "tracked.txt"},
		{"stash", "list"},
		{"ls-files"},
	} {
		if out, code, err := ExecGitRead(dir, args...); err != nil || code != 0 {
			t.Fatalf("ExecGitRead(%v) code=%d err=%v\n%s", args, code, err, out)
		}
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("repository helper executed during a read:\n%s", b)
	}
}

func TestParseGitReadArgv(t *testing.T) {
	valid := []struct {
		in   string
		want []string
	}{
		{"git status --short", []string{"status", "--short"}},
		{"git diff --stat", []string{"diff", "--stat"}},
		{"git log --pretty=format:'%h %s'", []string{"log", "--pretty=format:%h %s"}},
		{"git log -- 'dir/a file'", []string{"log", "--", "dir/a file"}},
		{"git show HEAD~2", []string{"show", "HEAD~2"}},
		{"git stash list", []string{"stash", "list"}},
		{"git blame -L1,2 -- 'a file.go'", []string{"blame", "-L1,2", "--", "a file.go"}},
		{"git ls-files --cached", []string{"ls-files", "--cached"}},
		{`git log --pretty=format:"%h: %s"`, []string{"log", "--pretty=format:%h: %s"}},
		{`git diff -- 'say "hi"'`, []string{"diff", "--", `say "hi"`}},
		{`git diff -- 'say \"hi\"'`, []string{"diff", "--", `say \"hi\"`}},
	}
	for _, c := range valid {
		got, ok := parseGitReadArgv(c.in)
		if !ok {
			t.Errorf("parseGitReadArgv(%q) rejected a valid read", c.in)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseGitReadArgv(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	invalid := []string{
		"git status; touch /tmp/pwned",
		"git status && touch /tmp/pwned",
		"git status $(touch /tmp/pwned)",
		"git status `touch /tmp/pwned`",
		"git status $HOME",
		"git status > /tmp/pwned",
		"git status --output /tmp/pwned",
		"git status --output=/tmp/pwned",
		"git diff --ext-diff",
		"git diff --textconv",
		"git log --show-signature",
		`git -c core.pager=touch\ /tmp/pwned status`,
		"git --git-dir=/tmp status",
		"git -C /tmp status",
		"git status | cat",
		"git stash pop",
		"git stash list -p",
		"git push",
		"git config --global core.hooksPath /tmp",
		"git 'status",
		`git status "unterminated`,
		`git status "unterminated\"`,
	}
	for _, in := range invalid {
		if got, ok := parseGitReadArgv(in); ok {
			t.Errorf("parseGitReadArgv(%q) accepted unsafe input: %q", in, got)
		}
	}
}

func TestSplitShellWords(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"one two", []string{"one", "two"}},
		{"  one\t two  ", []string{"one", "two"}},
		{`one\ two`, []string{"one two"}},
		{`'one two'`, []string{"one two"}},
		{`"one two"`, []string{"one two"}},
		{`a"b"c`, []string{"abc"}},
		{`"a\"b"`, []string{`a"b`}},
		{`"a\\b"`, []string{`a\b`}},
	}
	for _, c := range cases {
		got, ok := splitShellWords(c.in)
		if !ok {
			t.Errorf("splitShellWords(%q) rejected valid input", c.in)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitShellWords(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseGitReadArgvRejectsFileExfiltrationOptions(t *testing.T) {
	for _, in := range []string{
		"git diff --no-index /dev/null /etc/passwd",
		"git blame --contents /etc/passwd -- /dev/null",
		"git diff --src-prefix=/etc/ -- /tmp/x",
	} {
		if gitAutoApproved(in) || builtinAutoApproved(in) {
			t.Errorf("auto-approved file-exfiltration command: %q", in)
		}
		if _, ok := parseGitReadArgv(in); ok {
			t.Errorf("accepted file-exfiltration command: %q", in)
		}
	}
	if !strings.Contains(strings.Join(mustGitReadArgs(t, "git diff"), " "), "--no-ext-diff") {
		t.Fatal("git diff must force --no-ext-diff")
	}
}

func mustGitReadArgs(t *testing.T, in string) []string {
	t.Helper()
	args, ok := parseGitReadArgv(in)
	if !ok {
		t.Fatalf("parseGitReadArgv(%q) rejected", in)
	}
	return gitReadSubcommandArgs(args)
}
