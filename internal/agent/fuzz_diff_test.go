package agent

import (
	"strings"
	"testing"
)

// FuzzParseUnifiedDiffDoesNotPanic exercises the production gopls-diff parser
// and hunk applicator. Parsed patches are applied to fixed content so the
// fuzzer can reach apply-time bounds and consistency checks without touching
// the filesystem.
func FuzzParseUnifiedDiffDoesNotPanic(f *testing.F) {
	seeds := []string{
		"",
		"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n",
		"--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n context\n-old\n+new\n",
		"diff --git a/a.go b/a.go\nindex 123..456 100644\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@ fn\n a\n-b\n+c\n d\n",
		"--- /dev/null\n+++ b/new.go\n@@ -0,0 +1 @@\n+new\n",
		"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n\\ No newline at end of file\n",
		"--- a/a.go\n+++ b/a.go\n@@ -999999999999999999999 +1 @@\n-old\n+new\n",
		"--- a/../escape.go\n+++ b/../escape.go\n@@ -1 +1 @@\n-old\n+new\n",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, patch string) {
		files, err := parseUnifiedDiff([]byte(patch))
		if err != nil {
			return
		}
		for _, file := range files {
			if len(file.hunks) == 0 {
				continue
			}
			// The result is allowed to be either a successful application or a
			// classified mismatch/range error. It must never panic.
			_, _ = applyFileHunks("context\nold\nline\n", file.hunks)
		}
	})
}

// FuzzDiffLinesRender exercises the in-memory diff renderer used for tool
// previews. The renderer must handle arbitrary text without a panic.
func FuzzDiffLinesRender(f *testing.F) {
	for _, seed := range [][2]string{
		{"", ""},
		{"a\nb\n", "a\nc\n"},
		{"one\ntwo\nthree\n", "one\n2\nthree\n"},
		{strings.Repeat("same\n", 20), strings.Repeat("changed\n", 20)},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, oldText, newText string) {
		hunks := diffLines(oldText, newText)
		_ = renderDiff(hunks, false, 10)
		_ = renderDiff(hunks, true, 10)
	})
}
