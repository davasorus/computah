package agent

import "strings"

// firstSentence trims a tool description to its first sentence for /tools.
func firstSentence(s string) string {
	if i := strings.IndexByte(s, '.'); i != -1 {
		return s[:i+1]
	}
	return s
}
