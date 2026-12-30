package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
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

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestReadDisablesRepositoryHelpers(t *testing.T) {
	requireGit(t)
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
		if out, code, err := Read(testContext(t), dir, args...); err != nil || code != 0 {
			t.Fatalf("Read(%v) code=%d err=%v\n%s", args, code, err, out)
		}
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("repository helper executed during a read:\n%s", b)
	}
}

func TestParseReadArgv(t *testing.T) {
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
		got, ok := ParseReadArgv(c.in)
		if !ok {
			t.Errorf("ParseReadArgv(%q) rejected a valid read", c.in)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseReadArgv(%q) = %q, want %q", c.in, got, c.want)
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
		if got, ok := ParseReadArgv(in); ok {
			t.Errorf("ParseReadArgv(%q) accepted unsafe input: %q", in, got)
		}
	}
}

func TestParseReadArgvRejectsFileExfiltrationOptions(t *testing.T) {
	for _, in := range []string{
		"git diff --no-index /dev/null /etc/passwd",
		"git blame --contents /etc/passwd -- /dev/null",
		"git diff --src-prefix=/etc/ -- /tmp/x",
	} {
		if _, ok := ParseReadArgv(in); ok {
			t.Errorf("accepted file-exfiltration command: %q", in)
		}
	}
	args, ok := ParseReadArgv("git diff")
	if !ok {
		t.Fatal("git diff rejected")
	}
	if !strings.Contains(strings.Join(gitReadSubcommandArgs(args), " "), "--no-ext-diff") {
		t.Fatal("git diff must force --no-ext-diff")
	}
}

func TestReadResultRejectsNonRepo(t *testing.T) {
	requireGit(t)
	r := ReadResult(testContext(t), t.TempDir(), "rev-parse", "--abbrev-ref", "HEAD")
	if r.OK() {
		t.Fatal("non-repository Git read must not be OK")
	}
	if r.ExitCode == 0 {
		t.Fatalf("non-repository exit code = 0, want non-zero: %+v", r)
	}
}

func TestReadOutputIsBounded(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "config", "user.name", "Test")
	testGit(t, dir, "config", "user.email", "test@example.com")
	large := filepath.Join(dir, "large.txt")
	line := strings.Repeat("x", 1000) + "\n"
	var b strings.Builder
	for b.Len() < 200*1024 {
		b.WriteString(line)
	}
	if err := os.WriteFile(large, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "large.txt")
	testGit(t, dir, "commit", "-qm", "test: add large file")
	r := ReadResult(testContext(t), dir, "log", "-p", "--max-count=1")
	if !r.OK() {
		t.Fatalf("git log failed: %+v", r)
	}
	if len(r.Output) > 100*1024+200 {
		t.Fatalf("git read output is not bounded: %d bytes", len(r.Output))
	}
}

func TestInRepo(t *testing.T) {
	requireGit(t)
	if InRepo(testContext(t), t.TempDir()) {
		t.Fatal("temporary directory must not be a Git repository")
	}
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	if !InRepo(testContext(t), dir) {
		t.Fatal("initialized directory must be a Git repository")
	}
}

func TestReadHonorsCanceledContext(t *testing.T) {
	requireGit(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := ReadResult(ctx, t.TempDir(), "status")
	if r.Err == nil || r.OK() {
		t.Fatalf("canceled read must fail: %+v", r)
	}
}

func TestParseObjectID(t *testing.T) {
	const id40 = "0123456789abcdef0123456789abcdef01234567"
	const id64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []struct {
		in   string
		want string
	}{
		{id40, id40},
		{"warning: LF will be replaced by CRLF\n" + id40 + "\n", id40},
		{id64, id64},
		{"abc123", ""},
		{"not-an-object-id", ""},
		{"0123456789abcdef0123456789abcdef0123456g", ""},
		{"short " + id40[:39], ""},
	}
	for _, tc := range cases {
		if got := ParseObjectID(tc.in); got != tc.want {
			t.Errorf("ParseObjectID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
