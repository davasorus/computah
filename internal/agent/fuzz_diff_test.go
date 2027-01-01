package agent

import (
	"testing"

	"github.com/davasorus/computah/internal/diff"
)

func TestUnifiedDiffCompatibilitySeeds(t *testing.T) {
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
		files, err := diff.ParsePatch([]byte(seed))
		if err != nil {
			continue
		}
		for _, file := range files {
			if len(file.Hunks) == 0 {
				continue
			}
			_, _ = diff.ApplyPatchHunks("context\nold\nline\n", file.Hunks)
		}
	}
}
