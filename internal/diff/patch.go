package diff

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
)

// PatchHunk is one unified-diff hunk with ranges and raw prefixed lines.
type PatchHunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Lines    []string
}

// PatchFile is one file entry in a unified diff.
type PatchFile struct {
	OldPath string
	NewPath string
	Hunks   []PatchHunk
}

// ParsePatch parses the text/unified-diff subset emitted by gopls rename -d.
// It rejects unsupported metadata, binary patches, and ambiguous paths.
func ParsePatch(patch []byte) ([]PatchFile, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(patch)))
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var files []PatchFile
	var current *PatchFile
	var hunk *PatchHunk
	flushHunk := func() {
		if current != nil && hunk != nil {
			current.Hunks = append(current.Hunks, *hunk)
			hunk = nil
		}
	}
	flushFile := func() {
		flushHunk()
		if current != nil {
			files = append(files, *current)
			current = nil
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "diff ") || strings.HasPrefix(line, "index ") || line == "":
			continue
		case strings.HasPrefix(line, "--- "):
			flushFile()
			current = &PatchFile{}
			current.OldPath = ParsePatchPath(strings.TrimSpace(strings.TrimPrefix(line, "--- ")))
		case strings.HasPrefix(line, "+++ "):
			if current == nil {
				return nil, fmt.Errorf("malformed diff: +++ before ---")
			}
			current.NewPath = ParsePatchPath(strings.TrimSpace(strings.TrimPrefix(line, "+++ ")))
		case strings.HasPrefix(line, "@@ "):
			if current == nil {
				return nil, fmt.Errorf("malformed diff: hunk before file header")
			}
			flushHunk()
			h, err := parsePatchHunkHeader(line)
			if err != nil {
				return nil, err
			}
			hunk = &h
		default:
			if hunk == nil {
				if strings.HasPrefix(line, "Binary files ") {
					return nil, fmt.Errorf("binary diffs are not supported")
				}
				return nil, fmt.Errorf("malformed diff metadata: %s", line)
			}
			hunk.Lines = append(hunk.Lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read diff: %w", err)
	}
	flushFile()
	return files, nil
}

// ParsePatchPath removes timestamps, quotes, and standard a/ or b/ prefixes.
func ParsePatchPath(path string) string {
	if i := strings.IndexByte(path, '\t'); i >= 0 {
		path = path[:i]
	}
	if strings.HasPrefix(path, `"`) {
		if unquoted, err := strconv.Unquote(path); err == nil {
			path = unquoted
		}
	}
	path = strings.TrimSpace(path)
	if strings.HasPrefix(path, "a/") || strings.HasPrefix(path, "b/") {
		path = path[2:]
	}
	return path
}

func parsePatchHunkHeader(line string) (PatchHunk, error) {
	var h PatchHunk
	n, _ := fmt.Sscanf(line, "@@ -%d,%d +%d,%d @@", &h.OldStart, &h.OldCount, &h.NewStart, &h.NewCount)
	if n != 4 {
		n, _ = fmt.Sscanf(line, "@@ -%d +%d @@", &h.OldStart, &h.NewStart)
		if n != 2 {
			return h, fmt.Errorf("malformed hunk header %q", line)
		}
		h.OldCount, h.NewCount = 1, 1
	}
	if h.OldCount < 0 || h.NewCount < 0 {
		return h, fmt.Errorf("invalid hunk range in %q", line)
	}
	return h, nil
}

// ApplyPatchHunks applies validated patch hunks to content. It does not touch
// the filesystem or confine paths.
func ApplyPatchHunks(content string, hunks []PatchHunk) (string, error) {
	originalEndsWithNewline := strings.HasSuffix(content, "\n")
	lines := strings.Split(content, "\n")
	if content == "" {
		lines = nil
	} else if originalEndsWithNewline {
		lines = lines[:len(lines)-1]
	}
	sourceLineEndsWithNewline := func(index int) bool {
		return index < len(lines)-1 || originalEndsWithNewline
	}
	var out []string
	cursor := 0
	resultEndsWithNewline := originalEndsWithNewline
	for _, h := range hunks {
		if h.OldStart < 1 && h.OldCount > 0 {
			return "", fmt.Errorf("invalid old start %d", h.OldStart)
		}
		start := h.OldStart - 1
		if h.OldCount == 0 {
			start = h.OldStart
		}
		if start < cursor || start > len(lines) {
			return "", fmt.Errorf("hunk old range starts at %d, current offset is %d", h.OldStart, cursor)
		}
		out = append(out, lines[cursor:start]...)
		if start > cursor {
			resultEndsWithNewline = sourceLineEndsWithNewline(start - 1)
		}
		pos := start
		oldSeen, newSeen := 0, 0
		previousKind := byte(0)
		for _, raw := range h.Lines {
			if raw == "" {
				return "", fmt.Errorf("empty diff line")
			}
			switch raw[0] {
			case ' ':
				if pos >= len(lines) || oldSeen >= h.OldCount {
					return "", fmt.Errorf("context line exceeds old hunk range")
				}
				if lines[pos] != raw[1:] {
					return "", fmt.Errorf("context mismatch at line %d: %q != %q", pos+1, lines[pos], raw[1:])
				}
				out = append(out, lines[pos])
				resultEndsWithNewline = sourceLineEndsWithNewline(pos)
				pos++
				oldSeen++
				newSeen++
				previousKind = ' '
			case '-':
				if pos >= len(lines) || oldSeen >= h.OldCount {
					return "", fmt.Errorf("deleted line exceeds old hunk range")
				}
				if lines[pos] != raw[1:] {
					return "", fmt.Errorf("delete mismatch at line %d: %q != %q", pos+1, lines[pos], raw[1:])
				}
				pos++
				oldSeen++
				previousKind = '-'
			case '+':
				if newSeen >= h.NewCount {
					return "", fmt.Errorf("added line exceeds new hunk range")
				}
				out = append(out, raw[1:])
				resultEndsWithNewline = true
				newSeen++
				previousKind = '+'
			case '\\':
				if !strings.Contains(raw, "No newline at end of file") {
					return "", fmt.Errorf("unsupported diff line %q", raw)
				}
				switch previousKind {
				case ' ', '+':
					resultEndsWithNewline = false
				case '-':
					// The marker describes the old side only. The new side keeps
					// its own newline state unless a later marker says otherwise.
				default:
					return "", fmt.Errorf("newline marker without a preceding diff line")
				}
			default:
				return "", fmt.Errorf("unsupported diff line %q", raw)
			}
		}
		if oldSeen != h.OldCount || newSeen != h.NewCount {
			return "", fmt.Errorf("hunk count mismatch: old %d/%d new %d/%d", oldSeen, h.OldCount, newSeen, h.NewCount)
		}
		cursor = pos
	}
	if cursor < len(lines) {
		out = append(out, lines[cursor:]...)
		resultEndsWithNewline = originalEndsWithNewline
	}
	result := strings.Join(out, "\n")
	if len(out) > 0 && resultEndsWithNewline {
		result += "\n"
	}
	return result, nil
}
