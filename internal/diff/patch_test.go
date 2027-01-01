package diff

import "testing"

func TestParseAndApplyPatch(t *testing.T) {
	patch := []byte("--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n context\n-old\n+new\n")
	files, err := ParsePatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].OldPath != "a.go" || files[0].NewPath != "a.go" {
		t.Fatalf("files = %#v", files)
	}
	if len(files[0].Hunks) != 1 {
		t.Fatalf("hunks = %#v", files[0].Hunks)
	}
	got, err := ApplyPatchHunks("context\nold\n", files[0].Hunks)
	if err != nil {
		t.Fatal(err)
	}
	if got != "context\nnew\n" {
		t.Fatalf("got %q", got)
	}
}

func TestParsePatchRejectsMalformedInput(t *testing.T) {
	for _, patch := range []string{
		"+++ b/a.go\n",
		"@@ -1 +1 @@\n",
		"--- a/a.go\n+++ b/a.go\nBinary files a and b differ\n",
		"--- a/a.go\n+++ b/a.go\n@@ bad @@\n",
	} {
		if _, err := ParsePatch([]byte(patch)); err == nil {
			t.Fatalf("expected error for %q", patch)
		}
	}
}

func TestApplyPatchHunksRejectsMismatch(t *testing.T) {
	files, err := ParsePatch([]byte("--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPatchHunks("different\n", files[0].Hunks); err == nil {
		t.Fatal("expected mismatch")
	}
}

func TestParsePatchPath(t *testing.T) {
	for input, want := range map[string]string{
		"a/file.go":             "file.go",
		"b/file.go":             "file.go",
		"a/file.go\t2026-01-01": "file.go",
		`"a/file name.go"`:      "file name.go",
	} {
		if got := ParsePatchPath(input); got != want {
			t.Fatalf("ParsePatchPath(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestApplyPatchHunksNoNewlineMarker(t *testing.T) {
	tests := []struct {
		name    string
		content string
		patch   string
		want    string
	}{
		{
			name:    "new side has no newline",
			content: "old\n",
			patch:   "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n\\ No newline at end of file\n",
			want:    "new",
		},
		{
			name:    "old side has no newline",
			content: "old",
			patch:   "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n",
			want:    "new\n",
		},
		{
			name:    "both sides have no newline",
			content: "old",
			patch:   "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n\\ No newline at end of file\n",
			want:    "new",
		},
		{
			name:    "context line keeps existing newline",
			content: "same\nold\n",
			patch:   "--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n same\n-old\n+new\n",
			want:    "same\nnew\n",
		},
		{
			name:    "deleted final unterminated line keeps previous newline",
			content: "keep\nremove",
			patch:   "--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,1 @@\n keep\n-remove\n\\ No newline at end of file\n",
			want:    "keep\n",
		},
		{
			name:    "new file without final newline",
			content: "",
			patch:   "--- /dev/null\n+++ b/a.go\n@@ -0,0 +1,1 @@\n+new\n\\ No newline at end of file\n",
			want:    "new",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, err := ParsePatch([]byte(tt.patch))
			if err != nil {
				t.Fatal(err)
			}
			got, err := ApplyPatchHunks(tt.content, files[0].Hunks)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyPatchHunksRejectsMisplacedNewlineMarker(t *testing.T) {
	patch := []byte("--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n\\ No newline at end of file\n-old\n+new\n")
	files, err := ParsePatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPatchHunks("old\n", files[0].Hunks); err == nil {
		t.Fatal("expected a misplaced newline marker to fail")
	}
}

func FuzzPatchParseAndApply(f *testing.F) {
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
		files, err := ParsePatch([]byte(patch))
		if err != nil {
			return
		}
		for _, file := range files {
			if len(file.Hunks) == 0 {
				continue
			}
			_, _ = ApplyPatchHunks("context\nold\nline\n", file.Hunks)
		}
	})
}
