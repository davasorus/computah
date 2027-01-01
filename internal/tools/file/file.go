// Package file implements read-only filesystem inspection inside a confined
// root. It has no runtime, session, approval, or presentation dependencies.
package file

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

// Root confines file inspection to one directory tree.
type Root struct {
	Path string
}

// Resolve returns the canonical path for p within the root.
func (r Root) Resolve(p string) (string, error) {
	if p == "" {
		p = "."
	}
	return core.ConfinePath(r.Path, p)
}

// Read returns a file, or a line window when offset or limit is positive.
func (r Root) Read(path string, offset, limit int) string {
	resolved, err := r.Resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	content := string(data)
	if offset > 0 || limit > 0 {
		lines := strings.Split(content, "\n")
		start := 0
		if offset > 0 {
			start = offset - 1
		}
		if start >= len(lines) {
			return fmt.Sprintf("ERROR: offset %d beyond end of file (%d lines)", offset, len(lines))
		}
		end := len(lines)
		if limit > 0 && start+limit < end {
			end = start + limit
		}
		return fmt.Sprintf("(lines %d-%d of %d)\n%s", start+1, end, len(lines),
			strings.Join(lines[start:end], "\n"))
	}
	const maxReadBytes = 256 * 1024
	if len(content) > maxReadBytes {
		return content[:maxReadBytes] + "\n...[truncated at 256KB — use offset/limit to read further]"
	}
	return content
}

// ListDir returns entry names, with a slash after directories.
func (r Root) ListDir(path string) string {
	resolved, err := r.Resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	var b strings.Builder
	for _, entry := range entries {
		if entry.IsDir() {
			b.WriteString(entry.Name() + "/\n")
		} else {
			b.WriteString(entry.Name() + "\n")
		}
	}
	if b.Len() == 0 {
		return "(empty directory)"
	}
	return b.String()
}

// Glob finds files whose base names match pattern.
func (r Root) Glob(pattern, path string) string {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "ERROR: pattern must not be empty"
	}
	root, err := r.Resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	const maxMatches = 500
	skip := map[string]bool{".git": true, "node_modules": true, ".vscode": true, "vendor": true}
	var b strings.Builder
	matches := 0
	skipped := 0
	_ = filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped++
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if matches >= maxMatches {
			return filepath.SkipAll
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil // never follow a link out of the root
		}
		if entry.IsDir() {
			if skip[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if ok, _ := filepath.Match(pattern, entry.Name()); ok {
			rel, _ := filepath.Rel(root, p)
			b.WriteString(rel + "\n")
			matches++
		}
		return nil
	})
	if matches == 0 {
		if skipped > 0 {
			return fmt.Sprintf("(no files match; %d unreadable path(s) skipped)", skipped)
		}
		return "(no files match)"
	}
	if matches >= maxMatches {
		b.WriteString("...[match limit reached; narrow the pattern or path]\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "...[%d unreadable path(s) skipped]\n", skipped)
	}
	return b.String()
}

// Search finds text that matches a Go regular expression below path.
// include can filter files, for example with Git's tracked and untracked
// work-tree set. A nil function includes every file. Paths are absolute.
// Search never follows symbolic links.
func (r Root) Search(pattern, path string, include func(path string) bool) string {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "ERROR: invalid regex: " + err.Error()
	}
	root, err := r.Resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	const (
		maxMatches  = 200
		maxFileSize = 1 << 20 // skip files over 1MB
	)
	skip := map[string]bool{".git": true, "node_modules": true, ".vscode": true}
	var b strings.Builder
	matches := 0
	skipped := 0
	_ = filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped++
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if matches >= maxMatches {
			return filepath.SkipAll
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil // never follow a link out of the root
		}
		if entry.IsDir() {
			if skip[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if include != nil && !include(p) {
			return nil
		}
		if info, err := entry.Info(); err != nil || info.Size() > maxFileSize {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 512)], 0) != -1 {
			return nil // unreadable or binary
		}
		relp, _ := filepath.Rel(root, p)
		for i, line := range strings.Split(string(data), "\n") {
			if matches >= maxMatches {
				break
			}
			if re.MatchString(line) {
				if len(line) > 200 {
					line = line[:200] + "..."
				}
				fmt.Fprintf(&b, "%s:%d: %s\n", relp, i+1, strings.TrimSpace(line))
				matches++
			}
		}
		return nil
	})
	if matches == 0 {
		if skipped > 0 {
			return fmt.Sprintf("(no matches; %d unreadable path(s) skipped)", skipped)
		}
		return "(no matches)"
	}
	if matches >= maxMatches {
		b.WriteString("...[match limit reached; narrow the pattern or path]\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "...[%d unreadable path(s) skipped]\n", skipped)
	}
	return b.String()
}

// Tree renders a depth-limited directory tree.
func (r Root) Tree(path string, depth int) string {
	root, err := r.Resolve(path)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	if depth <= 0 {
		depth = 3
	}
	skip := map[string]bool{
		".git": true, "node_modules": true, ".vscode": true,
		"vendor": true, "dist": true, "build": true,
	}
	const maxEntries = 500
	var b strings.Builder
	count := 0
	var walk func(dir, prefix string, level int) bool
	walk = func(dir, prefix string, level int) bool {
		if level > depth {
			return true
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		var dirs, files []os.DirEntry
		for _, entry := range entries {
			if entry.IsDir() {
				dirs = append(dirs, entry)
			} else {
				files = append(files, entry)
			}
		}
		ordered := append(dirs, files...)
		for i, entry := range ordered {
			if count >= maxEntries {
				b.WriteString(prefix + "…[tree truncated at 500 entries]\n")
				return false
			}
			last := i == len(ordered)-1
			branch, cont := "├── ", "│   "
			if last {
				branch, cont = "└── ", "    "
			}
			name := entry.Name()
			if entry.IsDir() {
				if skip[name] {
					b.WriteString(prefix + branch + name + "/ …(skipped)\n")
					count++
					continue
				}
				b.WriteString(prefix + branch + name + "/\n")
				count++
				if !walk(filepath.Join(dir, name), prefix+cont, level+1) {
					return false
				}
			} else {
				b.WriteString(prefix + branch + name + "\n")
				count++
			}
		}
		return true
	}
	b.WriteString(root + "\n")
	walk(root, "", 1)
	return b.String()
}
