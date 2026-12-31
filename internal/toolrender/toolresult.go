package toolrender

import (
	"fmt"
	"strings"
)

// Result summarizes a tool result for the transcript. The model receives the
// full result; this is solely for the user-facing event stream.
func Result(tool, result string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		return ""
	}
	if strings.HasPrefix(result, "ERROR") {
		return firstLine(result, 140)
	}
	switch tool {
	case "read_file":
		if strings.HasPrefix(result, "(lines ") {
			// Windowed reads already carry an exact range.
			return firstLine(result, 140)
		}
		lines := countNonEmptyLines(result)
		if lines == 0 {
			return "read empty file"
		}
		return fmt.Sprintf("read %d %s", lines, plural(lines, "line", "lines"))
	case "list_dir":
		if result == "(empty directory)" {
			return result
		}
		return countLabel(countNonEmptyLines(result), "entry", "entries")
	case "glob":
		if result == "(no files match)" {
			return result
		}
		return countLabel(countNonEmptyLines(result), "file", "files")
	case "search_files":
		if result == "(no matches)" {
			return result
		}
		return countLabel(countNonEmptyLines(result), "match", "matches")
	case "tree":
		return countLabel(countNonEmptyLines(result), "entry", "entries")
	case "code_search":
		return firstLine(result, 140)
	}
	return ""
}

func countLabel(n int, singular, pluralForm string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, singular)
	}
	return fmt.Sprintf("%d %s", n, pluralForm)
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return singular
	}
	return pluralForm
}

func firstLine(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if truncated := truncateRunes(s, max); truncated != s {
		return truncated + "…"
	}
	return s
}

// truncateRunes returns s unchanged when it has at most max runes. When it
// must cut, the result ends at a rune boundary so the transcript never
// contains a split UTF-8 sequence.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		if s == "" {
			return s
		}
		return ""
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func countNonEmptyLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "...[") {
			n++
		}
	}
	return n
}
