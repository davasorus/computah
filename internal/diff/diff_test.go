package diff

import (
	"strings"
	"testing"
)

func TestLinesSingleTokenChange(t *testing.T) {
	oldT := "type Config struct {\n\tHost     string\n\tPort     String\n\tUser     string\n\tPassword string\n\tDBName   string\n}\n"
	newT := strings.Replace(oldT, "Port     String", "Port     string", 1)
	hunks := Lines(oldT, newT)
	if len(hunks) != 1 {
		t.Fatalf("want 1 hunk, got %d", len(hunks))
	}
	minus, plus, ctx := 0, 0, 0
	for _, line := range hunks[0].Lines {
		switch line.Kind {
		case '-':
			minus++
		case '+':
			plus++
		case ' ':
			ctx++
		}
	}
	if minus != 1 || plus != 1 {
		t.Fatalf("single-line change must be 1 -/+ pair, got -%d +%d", minus, plus)
	}
	if ctx == 0 || ctx > 2*Context {
		t.Fatalf("context out of bounds: %d", ctx)
	}
	plain := Render(hunks, 40, Painter{})
	if !strings.Contains(plain, "- \tPort     String") || !strings.Contains(plain, "+ \tPort     string") {
		t.Fatalf("plain render wrong:\n%s", plain)
	}
	if !strings.Contains(plain, "@@ -") {
		t.Fatal("hunk header missing")
	}
}

func TestLinesIdentical(t *testing.T) {
	if Lines("a\nb\n", "a\nb\n") != nil {
		t.Fatal("identical texts must produce no hunks")
	}
}

func TestLinesMultipleHunks(t *testing.T) {
	oldT := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\n"
	newT := "a\nB\nc\nd\ne\nf\ng\nh\ni\nj\nK\nl\n"
	hunks := Lines(oldT, newT)
	if len(hunks) != 2 {
		t.Fatalf("distant changes must split into hunks, got %d:\n%s", len(hunks), Render(hunks, 40, Painter{}))
	}
	if hunks[1].OldStart <= hunks[0].OldStart {
		t.Fatal("hunk starts must be ordered")
	}
}

func TestLinesPureAddition(t *testing.T) {
	hunks := Lines("a\nb\n", "a\nnew line\nb\n")
	plain := Render(hunks, 40, Painter{})
	if !strings.Contains(plain, "+ new line") || strings.Contains(plain, "- ") {
		t.Fatalf("pure insertion rendered wrong:\n%s", plain)
	}
}

func TestLinesNewFile(t *testing.T) {
	hunks := Lines("", "line1\nline2\n")
	plain := Render(hunks, 40, Painter{})
	if !strings.Contains(plain, "+ line1") || !strings.Contains(plain, "+ line2") {
		t.Fatalf("new-file diff wrong:\n%s", plain)
	}
}

func TestRenderCapOverflow(t *testing.T) {
	var oldB, newB strings.Builder
	for i := 0; i < 60; i++ {
		oldB.WriteString("same\n")
		newB.WriteString("changed\n")
	}
	plain := Render(Lines(oldB.String(), newB.String()), 10, Painter{})
	if !strings.Contains(plain, "more changed lines") {
		t.Fatalf("overflow note missing:\n%s", plain[:min(200, len(plain))])
	}
	if strings.Count(plain, "changed") > 25 {
		t.Fatal("cap not enforced")
	}
}

func TestRenderUsesPainter(t *testing.T) {
	hunks := Lines("old\n", "new\n")
	var styles []string
	rendered := Render(hunks, 10, Painter{Color: true, Tint: func(style, text string) string {
		styles = append(styles, style)
		return text
	}})
	if !strings.Contains(rendered, "@@ -") {
		t.Fatalf("render wrong:\n%s", rendered)
	}
	if !contains(styles, StyleRed) || !contains(styles, StyleGreen) {
		t.Fatalf("styles = %v", styles)
	}
}

func TestHighlightSpan(t *testing.T) {
	got := HighlightSpan("\tPort     String", "\tPort     string")
	if !strings.Contains(got, "\033[7mS\033[27m") {
		t.Fatalf("changed char must be reverse-video: %q", got)
	}
	long := strings.Repeat("x", 400)
	if HighlightSpan(long, long+"y") != long {
		t.Fatal("oversized lines must not be styled")
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func FuzzLinesRender(f *testing.F) {
	for _, seed := range [][2]string{
		{"", ""},
		{"a\nb\n", "a\nc\n"},
		{"one\ntwo\nthree\n", "one\n2\nthree\n"},
		{strings.Repeat("same\n", 20), strings.Repeat("changed\n", 20)},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, oldText, newText string) {
		hunks := Lines(oldText, newText)
		_ = Render(hunks, 10, Painter{})
		_ = Render(hunks, 10, Painter{Color: true})
	})
}
