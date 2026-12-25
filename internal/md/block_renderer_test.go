package md

import (
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func TestBlockRendererStreamsCompletedLines(t *testing.T) {
	r := NewBlockRenderer(false, 80)
	// Partial line is not committed until a newline arrives.
	got := r.Render("**bol")
	if !strings.Contains(got, "bol") {
		t.Fatalf("partial = %q, want rendered partial", got)
	}
	if got := r.String(); got != "" {
		t.Fatalf("committed output before newline = %q", got)
	}
	got = r.Render("**bold**\n")
	if !strings.Contains(got, "bold") {
		t.Fatalf("completed line missing: %q", got)
	}
	if !strings.Contains(r.String(), "bold") {
		t.Fatalf("String() = %q, want completed output", r.String())
	}
}

func TestBlockRendererPreservesFenceState(t *testing.T) {
	old := core.UseColor
	core.UseColor = true
	defer func() { core.UseColor = old }()
	r := NewBlockRenderer(true, 80)
	r.AppendText("```go\nfmt.Println(**x**)\n")
	r.AppendText("```go\nfmt.Println(**x**)\n```\n")
	got := r.String()
	for _, want := range []string{"go", "**x**"} {
		if !strings.Contains(got, want) {
			t.Fatalf("fence output missing %q: %q", want, got)
		}
	}
}

func TestBlockRendererRendersTableIncrementally(t *testing.T) {
	r := NewBlockRenderer(false, 80)
	r.AppendText("| a | b |\n| --- | --- |\n")
	r.AppendText("| a | b |\n| --- | --- |\n| 1 | 2 |\n")
	r.Flush()
	got := r.String()
	if !strings.Contains(got, "a") || !strings.Contains(got, "b") || !strings.Contains(got, "1") || !strings.Contains(got, "2") {
		t.Fatalf("table content missing: %q", got)
	}
	if strings.Contains(got, "| --- |") {
		t.Fatalf("table separator was not rendered: %q", got)
	}
}

func TestBlockRendererFlushRendersPartialLine(t *testing.T) {
	r := NewBlockRenderer(false, 80)
	r.AppendText("**final**")
	r.Flush()
	if !strings.Contains(r.String(), "final") {
		t.Fatalf("partial line was not flushed: %q", r.String())
	}
}

func TestBlockRendererResetClearsState(t *testing.T) {
	r := NewBlockRenderer(false, 80)
	r.AppendText("```go\ncode\n")
	r.Reset()
	if r.String() != "" || r.sourceLen != 0 || r.source != "" || r.partial != "" || r.w.inFence {
		t.Fatal("Reset did not clear renderer state")
	}
	if got := r.Render("plain\n"); !strings.Contains(got, "plain") {
		t.Fatalf("renderer did not recover after reset: %q", got)
	}
}

func TestBlockRendererAppendHelpers(t *testing.T) {
	r := NewBlockRenderer(false, 80)
	r.AppendLine("first")
	r.AppendFinalLine("second")
	got := r.String()
	if !strings.Contains(got, "first") || !strings.Contains(got, "second") {
		t.Fatalf("append helpers missing output: %q", got)
	}
	stable, tail := r.RenderParts("first\nsecond\nthird")
	if !strings.Contains(stable, "first") || tail != "third" {
		t.Fatalf("RenderParts stable=%q tail=%q", stable, tail)
	}
}

func TestBlockRendererNarrowWidthWraps(t *testing.T) {
	r := NewBlockRenderer(false, 12)
	got := r.Render("a long line that wraps\n")
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if len(line) > 12 {
			t.Fatalf("line exceeds renderer width %d: %q", 12, line)
		}
	}
}
