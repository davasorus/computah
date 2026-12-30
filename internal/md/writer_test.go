package md

import (
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func TestMDStripsHTMLFromTerminalButKeepsRawEvents(t *testing.T) {
	saved := core.UseColor
	core.UseColor = true
	defer func() { core.UseColor = saved }()
	var out strings.Builder
	var raw []string
	m := NewMDWriterWithOptions(&out, true, func(line string) { raw = append(raw, line) })
	stream := "### Done\n<details>\n<summary>Checklist</summary>\n- [x] A\n</details>\n"
	m.Write(stream)
	m.Flush()
	got := out.String()
	for _, unwanted := range []string{"<details>", "<summary>", "</details>", "</summary>"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("terminal output contains raw tag %q:\n%s", unwanted, got)
		}
	}
	for _, want := range []string{"Done", "Checklist", "[x] A"} {
		if !strings.Contains(got, want) {
			t.Fatalf("terminal output missing %q:\n%s", want, got)
		}
	}
	rawJoined := strings.Join(raw, "\n")
	for _, want := range []string{"<details>", "<summary>Checklist</summary>"} {
		if !strings.Contains(rawJoined, want) {
			t.Fatalf("dashboard event should preserve raw %q: %q", want, rawJoined)
		}
	}
}

func TestMDStripsHTMLAcrossStreamedLines(t *testing.T) {
	saved := core.UseColor
	core.UseColor = true
	defer func() { core.UseColor = saved }()
	var out strings.Builder
	m := NewMDWriterWithOptions(&out, true, nil)
	for _, token := range []string{"<details>\n<sum", "mary>Files</summary>\n</details>"} {
		m.Write(token)
	}
	m.Flush()
	got := out.String()
	if strings.Contains(got, "<details>") || strings.Contains(got, "<summary>") {
		t.Fatalf("streamed tags leaked into terminal output: %q", got)
	}
	if !strings.Contains(got, "Files") {
		t.Fatalf("streamed tag text missing: %q", got)
	}
}

func TestMDKeepsHTMLInsideCodeSpansAndFences(t *testing.T) {
	// Inline code must stay literal so the model can explain markup.
	got := RenderMarkdownBlock("Use `<details>` to wrap a section.", true, 0)
	if !strings.Contains(got, "<details>") {
		t.Fatalf("inline code markup must remain literal: %q", got)
	}
	// Fenced examples must remain literal too.
	got = RenderMarkdownBlock("```html\n<details>\n<summary>Example</summary>\n</details>\n```", true, 0)
	for _, want := range []string{"<details>", "<summary>Example</summary>", "</details>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("fenced markup %q must remain literal: %q", want, got)
		}
	}
}

func TestMDDoesNotTreatComparisonsAsHTML(t *testing.T) {
	got := RenderMarkdownBlock("Check that x < y > z before continuing.", true, 0)
	if !strings.Contains(got, "x < y > z") {
		t.Fatalf("comparison text was altered: %q", got)
	}
}

func TestMDKeepsPlaceholdersAndIntrawordAsterisks(t *testing.T) {
	// MD-1: angle-bracket placeholders and unknown tag-like text are code.
	for _, src := range []string{
		"Use List<string> for the result.",
		"Pass --out <dir> to the command.",
		"if a < b > c then continue",
		"generic <T> and <dir>",
	} {
		got := RenderMarkdownBlock(src, true, 80)
		for _, want := range []string{"<string>", "<dir>", "< b >", "<T>"} {
			if strings.Contains(src, want) && !strings.Contains(got, want) {
				t.Fatalf("placeholder %q was removed from %q", want, got)
			}
		}
	}
	// MD-2: intraword asterisks are multiplication, not emphasis.
	for _, src := range []string{"2*3*4", "x * y = z", "a*b*c"} {
		got := RenderMarkdownBlock(src, true, 80)
		if strings.Contains(got, "\033[3m") {
			t.Fatalf("intraword asterisk became emphasis in %q", got)
		}
	}
	// Real emphasis still renders.
	got := RenderMarkdownBlock("use **bold** and *italic* here", true, 80)
	if !strings.Contains(got, "\033[1mbold\033[22m") || !strings.Contains(got, "\033[3mitalic\033[23m") {
		t.Fatalf("balanced emphasis did not render: %q", got)
	}
}

func TestRenderMarkdownBlockStripsDetails(t *testing.T) {
	src := "### Done\n\n<details>\n<summary>Checklist</summary>\n\n- [x] A\n- [ ] B\n\n</details>"
	out := RenderMarkdownBlock(src, true, 80)
	for _, unwanted := range []string{"<details>", "<summary>", "</summary>", "</details>"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("block renderer leaked %q:\n%s", unwanted, out)
		}
	}
	for _, want := range []string{"Done", "Checklist", "[x] A"} {
		if !strings.Contains(out, want) {
			t.Fatalf("block renderer missing %q:\n%s", want, out)
		}
	}
	plain := RenderMarkdownBlock(src, false, 80)
	if strings.Contains(plain, "<details>") || strings.Contains(plain, "<summary>") {
		t.Fatalf("plain block renderer leaked HTML:\n%s", plain)
	}
}

// ---------- markdown renderer ----------
func TestMDInlineStyles(t *testing.T) {
	m := NewMDWriter()
	out := m.renderLine("use **bold** and *italic* and `code` here")
	for _, want := range []string{"\033[1mbold\033[22m", "\033[3mitalic\033[23m", "\033[36mcode\033[0m"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
	// Unbalanced markers left alone: a lone * is multiplication.
	out = m.renderLine("x * y = z")
	if strings.Contains(out, "\033[3m") {
		t.Fatalf("lone asterisk must not italicize: %q", out)
	}
}

func TestMDFenceProtectsContent(t *testing.T) {
	old := core.UseColor
	core.UseColor = true
	defer func() { core.UseColor = old }()
	m := NewMDWriter()
	open := m.renderLine("```go")
	if !strings.Contains(open, "go") || !m.inFence {
		t.Fatalf("fence open failed: %q", open)
	}
	code := m.renderLine(`s := "**not bold**"`)
	if strings.Contains(code, "\033[1m") {
		t.Fatalf("emphasis must not apply inside fences: %q", code)
	}
	m.renderLine("```")
	if m.inFence {
		t.Fatal("fence must close")
	}
}

func TestMDStreamingAcrossTokens(t *testing.T) {
	// Tokens split mid-line and mid-marker must still assemble correctly —
	// this is the whole reason the renderer is line-buffered.
	old := core.UseColor
	core.UseColor = true
	defer func() { core.UseColor = old }()
	m := NewMDWriter()
	for _, tok := range []string{"he", "llo **wo", "rld**"} {
		m.Write(tok) // no newline yet: nothing printed, no panic
	}
	if string(m.buf) != "hello **world**" {
		t.Fatalf("buffer misassembled: %q", m.buf)
	}
}
