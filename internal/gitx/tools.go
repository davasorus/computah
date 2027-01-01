package gitx

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ReadFunc executes one read-only Git command in a repository. The caller
// owns path confinement and the execution policy.
type ReadFunc func(ctx context.Context, dir string, args ...string) (string, int, error)

// Reader supplies the runtime's hardened Git read implementation.
type Reader struct {
	Read ReadFunc
}

const (
	gitFieldSep  = "\x1f"
	gitRecordSep = "\x1e"
)

// Log returns recent commits, optionally scoped to path.
func (r Reader) Log(ctx context.Context, root, path string, count int) (string, int, error) {
	if count <= 0 {
		count = 15
	}
	if count > 100 {
		count = 100
	}
	format := strings.Join([]string{"%h", "%an", "%ad", "%s"}, gitFieldSep) + gitRecordSep
	args := []string{"log", "--date=short", fmt.Sprintf("--max-count=%d", count),
		"--pretty=format:" + format}
	if path != "" {
		args = append(args, "--", path)
	}
	return r.read(ctx, root, args...)
}

// Blame returns line ownership for path and an optional line range.
func (r Reader) Blame(ctx context.Context, root, path string, start, end int) (string, int, error) {
	args := []string{"blame", "--date=short"}
	if start > 0 {
		if end <= 0 || end < start {
			end = start
		}
		args = append(args, fmt.Sprintf("-L%d,%d", start, end))
	}
	args = append(args, "--", path)
	return r.read(ctx, root, args...)
}

// Show returns commit metadata and a patch.
func (r Reader) Show(ctx context.Context, root, ref string) (string, int, error) {
	return r.read(ctx, root, "show", "--stat", "--patch", ref)
}

func (r Reader) read(ctx context.Context, root string, args ...string) (string, int, error) {
	if r.Read == nil {
		return "", -1, fmt.Errorf("git reader is not configured")
	}
	return r.Read(ctx, root, args...)
}

// FormatLog turns separator-delimited git log output into a readable table.
func FormatLog(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "No commits (empty repository or no history for that path)."
	}
	var b strings.Builder
	for _, rec := range strings.Split(raw, gitRecordSep) {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		fields := strings.Split(rec, gitFieldSep)
		if len(fields) < 4 {
			continue
		}
		fmt.Fprintf(&b, "%s  %s  %s  %s\n", fields[0], fields[2], fields[1], fields[3])
	}
	out := b.String()
	if out == "" {
		return "No commits found."
	}
	return "Recent commits (hash  date  author  subject):\n" + out
}

// FormatShow keeps commit metadata, the stat, and the beginning of a patch.
// Tail-only truncation loses the commit message and file list when a large
// patch exceeds the tool budget. Limits count bytes but never split UTF-8.
func FormatShow(out string, budget int) string {
	if budget < 128 {
		budget = 128
	}
	if len(out) <= budget {
		return out
	}

	patchReserve := budget / 3
	contextLimit := budget - patchReserve
	patch := strings.Index(out, "diff --git ")
	if patch < 0 {
		return CutUTF8(out, budget)
	}

	context := CutUTF8(out[:patch], contextLimit)
	remaining := budget - len(context) - len("\n...[patch truncated]\n")
	if remaining < 1 {
		return context
	}
	return context + "\n...[patch truncated]\n" + CutUTF8(out[patch:], remaining)
}

// CutUTF8 limits s to limit bytes without splitting a UTF-8 rune.
func CutUTF8(s string, limit int) string {
	if limit < 0 {
		limit = 0
	}
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// LogResult formats a successful log command or its bounded error.
func LogResult(raw string, code int, err error) string {
	if err != nil {
		return "ERROR running git log: " + err.Error() + "\n" + Tail(raw, 1024)
	}
	if code != 0 {
		return "git log failed (exit " + strconv.Itoa(code) + "):\n" + Tail(raw, 2048)
	}
	return FormatLog(raw)
}

// BlameResult formats a successful blame command or its bounded error.
func BlameResult(file, raw string, code int, err error) string {
	if err != nil {
		return "ERROR running git blame: " + err.Error() + "\n" + Tail(raw, 1024)
	}
	if code != 0 {
		return "git blame failed (exit " + strconv.Itoa(code) + "):\n" + Tail(raw, 2048)
	}
	res := strings.TrimSpace(raw)
	if res == "" {
		return "No blame output (file may be untracked or empty)."
	}
	return "git blame for " + file + ":\n" + Tail(res, 4096)
}

// ShowResult formats a successful show command or its bounded error.
func ShowResult(ref, raw string, code int, err error) string {
	if err != nil {
		return "ERROR running git show: " + err.Error() + "\n" + Tail(raw, 1024)
	}
	if code != 0 {
		return "git show failed (exit " + strconv.Itoa(code) + "):\n" + Tail(raw, 2048)
	}
	res := strings.TrimSpace(raw)
	if res == "" {
		return "No output for ref " + ref + "."
	}
	return "git show " + ref + ":\n" + FormatShow(res, 6144)
}

// Tail keeps the last limit bytes of s without splitting UTF-8. Truncated
// output is marked so the model can tell it is incomplete.
func Tail(s string, limit int) string {
	if limit < 0 {
		limit = 0
	}
	if len(s) <= limit {
		return s
	}
	start := len(s) - limit
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return "...[truncated]\n" + s[start:]
}
