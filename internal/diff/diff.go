// Package diff computes line-oriented changes and renders unified hunks.
// It has no runtime, session, approval, or event-bus dependencies.
package diff

import (
	"fmt"
	"strings"
)

// Context is the number of unchanged lines shown around each change.
const Context = 2

// Line is one diff line. Kind is ' ', '-', or '+'.
type Line struct {
	Kind byte
	Text string
}

// Hunk is one contiguous changed region.
type Hunk struct {
	OldStart int
	NewStart int
	Lines    []Line
}

// Painter applies terminal styles. A nil Tint function disables styling.
type Painter struct {
	Color bool
	Tint  func(style, text string) string
}

// Style names passed to Painter.Tint.
const (
	StyleDim   = "dim"
	StyleRed   = "red"
	StyleGreen = "green"
)

// Lines computes hunks between two texts. It returns nil for equal text.
func Lines(oldText, newText string) []Hunk {
	if oldText == newText {
		return nil
	}
	a := strings.Split(oldText, "\n")
	b := strings.Split(newText, "\n")

	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	am, bm := a[pre:len(a)-suf], b[pre:len(b)-suf]

	var ops []Line
	if len(am)*len(bm) <= 250_000 {
		ops = lcsOps(am, bm)
	} else {
		for _, line := range am {
			ops = append(ops, Line{Kind: '-', Text: line})
		}
		for _, line := range bm {
			line := line
			ops = append(ops, Line{Kind: '+', Text: line})
		}
	}

	var hunks []Hunk
	oldLn, newLn := pre, pre
	for i := 0; i < len(ops); {
		for i < len(ops) && ops[i].Kind == ' ' {
			oldLn++
			newLn++
			i++
		}
		if i == len(ops) {
			break
		}
		h := Hunk{}
		var lines []Line
		lead := min(Context, oldLn)
		h.OldStart = oldLn - lead + 1
		h.NewStart = newLn - lead + 1
		for k := lead; k > 0; k-- {
			lines = append(lines, Line{Kind: ' ', Text: lineAt(a, oldLn-k)})
		}
		for i < len(ops) {
			if ops[i].Kind == ' ' {
				j := i
				for j < len(ops) && ops[j].Kind == ' ' {
					j++
				}
				if j < len(ops) && j-i <= 2*Context {
					for ; i < j; i++ {
						lines = append(lines, ops[i])
						oldLn++
						newLn++
					}
					continue
				}
				trail := min(Context, j-i)
				lines = append(lines, ops[i:i+trail]...)
				oldLn += j - i
				newLn += j - i
				i = j
				break
			}
			switch ops[i].Kind {
			case '-':
				oldLn++
			case '+':
				newLn++
			}
			lines = append(lines, ops[i])
			i++
		}
		if i == len(ops) {
			for k := 0; k < Context && oldLn+k < len(a) && newLn+k < len(b); k++ {
				lines = append(lines, Line{Kind: ' ', Text: a[oldLn+k]})
			}
		}
		h.Lines = lines
		hunks = append(hunks, h)
	}
	return hunks
}

func lineAt(lines []string, i int) string {
	if i >= 0 && i < len(lines) {
		return lines[i]
	}
	return ""
}

func lcsOps(a, b []string) []Line {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []Line
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, Line{Kind: ' ', Text: a[i]})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, Line{Kind: '-', Text: a[i]})
			i++
		default:
			ops = append(ops, Line{Kind: '+', Text: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, Line{Kind: '-', Text: a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, Line{Kind: '+', Text: b[j]})
	}
	return ops
}

// Render returns unified text. maxChanged caps displayed +/- lines.
func Render(hunks []Hunk, maxChanged int, painter Painter) string {
	if len(hunks) == 0 {
		return ""
	}
	var b strings.Builder
	changed := 0
	for _, h := range hunks {
		oldN, newN := 0, 0
		for _, line := range h.Lines {
			switch line.Kind {
			case ' ':
				oldN++
				newN++
			case '-':
				oldN++
			case '+':
				newN++
			}
		}
		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", h.OldStart, oldN, h.NewStart, newN)
		if painter.Color {
			b.WriteString(paint(painter, StyleDim, "    "+header) + "\n")
		} else {
			b.WriteString(header + "\n")
		}
		for idx := 0; idx < len(h.Lines); idx++ {
			line := h.Lines[idx]
			if line.Kind != ' ' {
				if changed >= maxChanged {
					b.WriteString(overflowNote(hunks, changed, painter))
					return b.String()
				}
				changed++
			}
			if painter.Color && line.Kind == '-' && idx+1 < len(h.Lines) && h.Lines[idx+1].Kind == '+' &&
				(idx+2 >= len(h.Lines) || h.Lines[idx+2].Kind != '+') &&
				(idx == 0 || h.Lines[idx-1].Kind != '-') {
				del, add := line.Text, h.Lines[idx+1].Text
				b.WriteString(paint(painter, StyleRed, "    - "+HighlightSpan(del, add)) + "\n")
				if changed < maxChanged {
					changed++
					b.WriteString(paint(painter, StyleGreen, "    + "+HighlightSpan(add, del)) + "\n")
					idx++
					continue
				}
			}
			switch {
			case !painter.Color:
				b.WriteString(string(line.Kind) + " " + line.Text + "\n")
			case line.Kind == '-':
				b.WriteString(paint(painter, StyleRed, "    - "+line.Text) + "\n")
			case line.Kind == '+':
				b.WriteString(paint(painter, StyleGreen, "    + "+line.Text) + "\n")
			default:
				b.WriteString(paint(painter, StyleDim, "      "+line.Text) + "\n")
			}
		}
	}
	return b.String()
}

func paint(painter Painter, style, text string) string {
	if painter.Tint == nil {
		return text
	}
	return painter.Tint(style, text)
}

func overflowNote(hunks []Hunk, shown int, painter Painter) string {
	total := 0
	for _, h := range hunks {
		for _, line := range h.Lines {
			if line.Kind != ' ' {
				total++
			}
		}
	}
	note := fmt.Sprintf("    … (+%d more changed lines — /diff <path> shows everything)", total-shown)
	if painter.Color {
		return paint(painter, StyleDim, note) + "\n"
	}
	return note + "\n"
}

// HighlightSpan marks the changed part of a line with reverse video.
func HighlightSpan(line, other string) string {
	if len(line) > 300 || len(other) > 300 {
		return line
	}
	p := 0
	for p < len(line) && p < len(other) && line[p] == other[p] {
		p++
	}
	s := 0
	for s < len(line)-p && s < len(other)-p && line[len(line)-1-s] == other[len(other)-1-s] {
		s++
	}
	if p+s >= len(line) {
		return line
	}
	return line[:p] + "\033[7m" + line[p:len(line)-s] + "\033[27m" + line[len(line)-s:]
}
