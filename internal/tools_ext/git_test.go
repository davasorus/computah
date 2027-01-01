package toolsext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/davasorus/computah/internal/agent"
)

func TestFormatGitLog(t *testing.T) {
	// Simulate the --pretty=format output: fields joined by gitFieldSep,
	// records by gitRecordSep, wrapped in the quotes git emits.
	rec := func(h, author, date, subj string) string {
		return strings.Join([]string{h, author, date, subj}, gitFieldSep)
	}
	raw := "'" + rec("abc123", "Sean", "2026-08-23", "feat: add git tools") +
		gitRecordSep + rec("def456", "Sean", "2026-08-22", "fix: confine paths") +
		gitRecordSep + "'"

	got := formatGitLog(raw)
	// Order is hash, date, author, subject.
	if !strings.Contains(got, "abc123  2026-08-23  Sean  feat: add git tools") {
		t.Errorf("first commit mis-formatted:\n%s", got)
	}
	if !strings.Contains(got, "def456  2026-08-22  Sean  fix: confine paths") {
		t.Errorf("second commit mis-formatted:\n%s", got)
	}
	if strings.Contains(got, gitFieldSep) || strings.Contains(got, gitRecordSep) {
		t.Error("separators leaked into formatted output")
	}
}

func TestFormatGitLogEmpty(t *testing.T) {
	if got := formatGitLog(""); !strings.Contains(got, "No commits") {
		t.Errorf("empty log should say no commits, got %q", got)
	}
	if got := formatGitLog("''"); !strings.Contains(got, "No commits") {
		t.Errorf("quoted-empty log should say no commits, got %q", got)
	}
}

// A malformed record (too few fields) must be skipped, not panic or emit junk.
func TestFormatGitLogMalformed(t *testing.T) {
	raw := "'" + "onlyonefield" + gitRecordSep +
		strings.Join([]string{"h", "a", "d", "s"}, gitFieldSep) + "'"
	got := formatGitLog(raw)
	if !strings.Contains(got, "h  d  a  s") {
		t.Errorf("valid record after malformed one should still format: %s", got)
	}
}

func TestFormatGitShowKeepsContextAndPatchStart(t *testing.T) {
	context := "commit abc123\nAuthor: Test <test@example.com>\nDate:   Thu Jan 1 00:00:00 2026 +0000\n\n" +
		"    fix: keep the important context\n\n file.txt | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n"
	patch := "diff --git a/file.txt b/file.txt\nindex 1111111..2222222 100644\n--- a/file.txt\n+++ b/file.txt\n" +
		"@@ -1 +1 @@\n-old line " + strings.Repeat("padding ", 200) + "\n+new line\n"
	out := context + patch

	got := formatGitShow(out, 1024)
	if len(got) > 1024 {
		t.Fatalf("formatted output is %d bytes, want at most 1024", len(got))
	}
	for _, want := range []string{
		"fix: keep the important context",
		"file.txt | 2 +-",
		"diff --git a/file.txt b/file.txt",
		"@@ -1 +1 @@",
		"...[patch truncated]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted output lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "+new line") {
		t.Fatalf("formatted output kept the patch tail:\n%s", got)
	}
}

func TestFormatGitShowLeavesSmallOutputUnchanged(t *testing.T) {
	out := "commit abc\n\n    subject\n\ndiff --git a/a b/a\n+change\n"
	if got := formatGitShow(out, 1024); got != out {
		t.Fatalf("small output changed:\n%q", got)
	}
}

func TestCutUTF8DoesNotSplitRunes(t *testing.T) {
	for limit := 1; limit < len("aé🙂b"); limit++ {
		got := cutUTF8("aé🙂b", limit)
		if len(got) > limit {
			t.Fatalf("cutUTF8 limit %d returned %d bytes", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("cutUTF8 limit %d split a rune: %q", limit, got)
		}
	}
}

// TestGitToolsNoShellInjection proves the git tools do not shell-interpret
// their arguments. It attempts an injection whose ONLY observable effect would
// be a side effect (creating a sentinel file); if the shell ran, the file
// appears. A string match on output is NOT used, because git echoes the ref
// back in its error message (which would false-positive). This guards the
// command-injection fix: git tools use argv exec (agent.ExecArgv), not a shell.
func TestGitToolsNoShellInjection(t *testing.T) {
	dir := t.TempDir()
	s := &agent.Sandbox{Root: dir}
	sentinel := filepath.Join(dir, "PWNED")

	// Each of these would create the sentinel IF the argument were shell-parsed.
	payloads := []func(){
		func() { toolGitShow(s, agent.ToolArgs{"ref": "HEAD; touch " + sentinel}) },
		func() { toolGitShow(s, agent.ToolArgs{"ref": "$(touch " + sentinel + ")"}) },
		func() { toolGitLog(s, agent.ToolArgs{"path": "x; touch " + sentinel}) },
		func() { toolGitBlame(s, agent.ToolArgs{"file": "y; touch " + sentinel}) },
	}
	for _, p := range payloads {
		p()
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("COMMAND INJECTION: a shell metacharacter payload created the sentinel file")
	}
}
