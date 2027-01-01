// Diff computation and rendering live in internal/diff. This file keeps the
// agent-facing API used by tool handlers, commands, and tests, and adapts the
// computed hunks to the core event payload consumed by the web dashboard.
package agent

import (
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/diff"
)

func diffLines(oldText, newText string) []diff.Hunk {
	return diff.Lines(oldText, newText)
}

func renderDiff(hunks []diff.Hunk, color bool, maxChanged int) string {
	return diff.Render(hunks, maxChanged, diff.Painter{Color: color, Tint: terminalTint})
}

func terminalTint(style, text string) string {
	switch style {
	case diff.StyleRed:
		return tint(cRed, text)
	case diff.StyleGreen:
		return tint(cGreen, text)
	default:
		return tint(cDim, text)
	}
}

// structuredHunks converts internal diff hunks into the core payload the
// web dashboard renders. It carries no styling: the browser chooses colors
// from each line's kind, so terminal ANSI never reaches the page (WEB-6).
func structuredHunks(hunks []diff.Hunk) []core.DiffHunk {
	out := make([]core.DiffHunk, 0, len(hunks))
	for _, h := range hunks {
		sh := core.DiffHunk{
			OldStart: h.OldStart,
			NewStart: h.NewStart,
			Lines:    make([]core.DiffLine, 0, len(h.Lines)),
		}
		for _, line := range h.Lines {
			sh.Lines = append(sh.Lines, core.DiffLine{Kind: string(line.Kind), Text: line.Text})
		}
		out = append(out, sh)
	}
	return out
}

// emitDiffPair emits the terminal/TUI styled diff and the structured web
// payload from the same hunks so the two never diverge.
func emitDiffPair(hunks []diff.Hunk, color bool, maxChanged int) {
	rendered := renderDiff(hunks, color, maxChanged)
	if rendered == "" {
		return
	}
	core.EmitDiffPair(rendered, structuredHunks(hunks))
}

func highlightSpan(line, other string) string {
	return diff.HighlightSpan(line, other)
}
