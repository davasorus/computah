package agent

import "unicode/utf8"

// clip truncates s to at most n bytes, appending an ellipsis when it does.
// It respects UTF-8 boundaries so multibyte runes are never split.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Back up to a rune boundary at or before n.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// cutRunes returns s unchanged when it has at most n runes. When it must cut,
// the result ends at a rune boundary and does not append a marker.
func cutRunes(s string, n int) string {
	if n <= 0 {
		if s == "" {
			return s
		}
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
