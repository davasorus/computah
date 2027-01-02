package toolhandler

import "github.com/davasorus/computah/internal/diff"

// renderDiff returns a bounded unified diff for model feedback.
func renderDiff(previous, current string) string {
	return tail(diff.Render(diff.Lines(previous, current), 40, diff.Painter{}), 2048)
}

// tail returns the last n bytes of s with the same truncation marker used by
// the existing agent tool results.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...[truncated]\n" + s[len(s)-n:]
}
