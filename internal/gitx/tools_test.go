package gitx

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReaderBuildsReadOnlyGitCommands(t *testing.T) {
	var calls [][]string
	reader := Reader{Read: func(_ context.Context, dir string, args ...string) (string, int, error) {
		if dir != "/work" {
			t.Fatalf("dir = %q", dir)
		}
		calls = append(calls, append([]string(nil), args...))
		return "", 0, nil
	}}

	_, _, _ = reader.Log(context.Background(), "/work", "/work/internal/agent", 25)
	_, _, _ = reader.Blame(context.Background(), "/work", "/work/main.go", 3, 9)
	_, _, _ = reader.Show(context.Background(), "/work", "HEAD~1")

	want := [][]string{
		{"log", "--date=short", "--max-count=25", "--pretty=format:%h\x1f%an\x1f%ad\x1f%s\x1e", "--", "/work/internal/agent"},
		{"blame", "--date=short", "-L3,9", "--", "/work/main.go"},
		{"show", "--stat", "--patch", "HEAD~1"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %#v, want %#v", calls, want)
	}
}

func TestReaderLogDefaultsAndCaps(t *testing.T) {
	for _, tc := range []struct{ in, want int }{{0, 15}, {-1, 15}, {101, 100}, {42, 42}} {
		var args []string
		reader := Reader{Read: func(_ context.Context, _ string, got ...string) (string, int, error) {
			args = got
			return "", 0, nil
		}}
		_, _, _ = reader.Log(context.Background(), ".", "", tc.in)
		if args[2] != "--max-count="+itoa(tc.want) {
			t.Errorf("count %d produced %q", tc.in, args[2])
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestFormatLog(t *testing.T) {
	rec := func(h, author, date, subj string) string {
		return strings.Join([]string{h, author, date, subj}, gitFieldSep)
	}
	raw := "'" + rec("abc123", "Sean", "2026-08-23", "feat: add git tools") +
		gitRecordSep + rec("def456", "Sean", "2026-08-22", "fix: confine paths") +
		gitRecordSep + "'"

	got := FormatLog(raw)
	for _, want := range []string{
		"abc123  2026-08-23  Sean  feat: add git tools",
		"def456  2026-08-22  Sean  fix: confine paths",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted log lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, gitFieldSep) || strings.Contains(got, gitRecordSep) {
		t.Error("separators leaked into formatted output")
	}
}

func TestFormatLogEmptyAndMalformed(t *testing.T) {
	for _, raw := range []string{"", "''", "onlyonefield" + gitRecordSep + "''"} {
		if got := FormatLog(raw); !strings.Contains(got, "No commits") {
			t.Errorf("FormatLog(%q) = %q", raw, got)
		}
	}
	raw := "'" + "onlyonefield" + gitRecordSep +
		strings.Join([]string{"h", "a", "d", "s"}, gitFieldSep) + "'"
	if got := FormatLog(raw); !strings.Contains(got, "h  d  a  s") {
		t.Fatalf("valid record after malformed one lost: %s", got)
	}
}

func TestFormatShowKeepsContextAndPatchStart(t *testing.T) {
	context := "commit abc123\nAuthor: Test <test@example.com>\nDate:   Thu Jan 1 00:00:00 2026 +0000\n\n" +
		"    fix: keep the important context\n\n file.txt | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n"
	patch := "diff --git a/file.txt b/file.txt\nindex 1111111..2222222 100644\n--- a/file.txt\n+++ b/file.txt\n" +
		"@@ -1 +1 @@\n-old line " + strings.Repeat("padding ", 200) + "\n+new line\n"
	out := context + patch

	got := FormatShow(out, 1024)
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

func TestFormatShowLeavesSmallOutputUnchanged(t *testing.T) {
	out := "commit abc\n\n    subject\n\ndiff --git a/a b/a\n+change\n"
	if got := FormatShow(out, 1024); got != out {
		t.Fatalf("small output changed:\n%q", got)
	}
}

func TestCutUTF8AndTailDoNotSplitRunes(t *testing.T) {
	for limit := 0; limit < len("aé🙂b"); limit++ {
		got := CutUTF8("aé🙂b", limit)
		if len(got) > limit {
			t.Fatalf("CutUTF8 limit %d returned %d bytes", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("CutUTF8 limit %d split a rune: %q", limit, got)
		}
		got = Tail("aé🙂b", limit)
		if !utf8.ValidString(got) {
			t.Fatalf("Tail limit %d split a rune: %q", limit, got)
		}
		if !strings.HasPrefix(got, "...[truncated]\n") {
			t.Fatalf("Tail limit %d lost truncation marker: %q", limit, got)
		}
	}
	if got := Tail("short", 10); got != "short" {
		t.Fatalf("short Tail = %q", got)
	}
}
