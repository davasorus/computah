package policy

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

// Builtin read-only commands that run without the y/N prompt. Everything that
// mutates state — git add/commit/push, gh pr create, builds, deletions —
// still requires explicit user approval.
var AutoApprovedPrefixes = []string{
	"git status", "git diff", "git log", "git show", "git ls-files",
	"git blame", "git stash list",
	"gh pr list", "gh pr view", "gh pr status", "gh issue list",
	"gh issue view", "gh repo view", "gh run list", "gh run view",
	// "code" is handled specially in BuiltinAutoApproved: allowed only without
	// flags, so "code ." opens silently but --install-extension prompts.
	// plain read-only shell commands (space-suffixed so "ls" can't match "lsblk")
	"ls ", "cat ", "head ", "tail ", "wc ", "stat ", "file ", "tree ",
	"which ", "grep ", "du ", "df ",
}

// AutoApprovedExact lists complete commands that are safe without a prompt.
var AutoApprovedExact = []string{
	"git branch", "git remote -v", "code",
	"ls", "pwd", "tree", "df", "du",
}

// BuiltinAutoApproved reports whether cmd is on the built-in read-only
// allowlist. It has no user allowlist or workspace path policy. Callers
// supply isGitRead because Git command parsing belongs to the Git adapter.
//
// Shell chaining or substitution disqualifies a command: a read-only prefix
// must not approve a later mutation.
func BuiltinAutoApproved(cmd string, isGitRead func(string) bool) bool {
	// Absolute disqualifiers: substitution, expansion, and redirection are
	// never safe to auto-approve. A genuinely read-only command needs none of
	// these — if present, fall through to the y/N prompt so a human sees it.
	if strings.ContainsAny(cmd, ";|`<>\n$(") {
		return false
	}
	// A && chain is approved only if EVERY segment is approved on its own —
	// "git status && rm -rf /" fails on the second segment.
	if strings.Contains(cmd, "&&") {
		for _, part := range strings.Split(cmd, "&&") {
			part = strings.TrimSpace(part)
			if part == "" || !BuiltinAutoApproved(part, isGitRead) {
				return false
			}
		}
		return true
	}
	if strings.Contains(cmd, "&") {
		return false // bare backgrounding is not auto-approvable
	}
	for _, e := range AutoApprovedExact {
		if cmd == e {
			return true
		}
	}
	// "code" opens files/folders in VS Code — auto-approve only when no
	// argument is a flag, so "code ." runs silently but --install-extension,
	// --command, etc. still prompt. A user allowlist entry can override.
	if strings.HasPrefix(cmd, "code ") {
		flagged := false
		for _, f := range strings.Fields(cmd)[1:] {
			if strings.HasPrefix(f, "-") {
				flagged = true
				break
			}
		}
		if !flagged {
			return true
		}
	}
	for _, p := range AutoApprovedPrefixes {
		if strings.HasPrefix(p, "git ") {
			continue // git uses the option-aware check below
		}
		if cmd == p || strings.HasPrefix(cmd, p) {
			// "file" and "tree" accept options that write output or
			// compile data. Revalidate the complete candidate.
			first := strings.Fields(cmd)[0]
			if first == "file" || first == "tree" {
				return SafeReadOnlyCommand(cmd)
			}
			return true
		}
	}
	// git is checked separately: a plain prefix match would make a write
	// option such as "git diff --output=file" auto-approved.
	if isGitRead == nil {
		return false
	}
	return isGitRead(cmd)
}

// AutoReadPathsSafe validates path-like arguments for commands that are
// silent only because they read. Options that take a file are checked both
// in --opt=value form and as the following token. Ambiguous tokens fail
// closed to a prompt rather than silently reading outside the workspace.
//
// isProtected is the caller's protected-path policy. A nil function skips
// that check, which is suitable only for tests of path containment.
func AutoReadPathsSafe(command, root string, isProtected func(string) bool) bool {
	for _, segment := range strings.Split(command, "&&") {
		words, ok := SplitShellWords(strings.TrimSpace(segment))
		if !ok || len(words) == 0 {
			return false
		}
		switch words[0] {
		case "cat", "cut", "df", "du", "file", "head", "ls",
			"stat", "tail", "tree", "wc":
		case "grep", "rg":
			// The first bare argument is the pattern. Remaining bare arguments
			// are paths and must still pass the workspace check.
		default:
			continue
		}
		patternSeen := false
		for _, arg := range words[1:] {
			candidate := arg
			if strings.HasPrefix(arg, "-") {
				// Option flags are not paths. For --name=value, check the
				// value too: it may be a file, directory, or other payload.
				_, value, found := strings.Cut(arg, "=")
				if !found || value == "" {
					continue
				}
				candidate = value
			}
			if candidate == "" {
				continue
			}
			if (words[0] == "grep" || words[0] == "rg") && !patternSeen {
				patternSeen = true
				if !looksLikePathArg(candidate) {
					continue
				}
			}
			if !autoReadPathAllowed(root, candidate, isProtected) {
				return false
			}
		}
	}
	return true
}

func looksLikePathArg(s string) bool {
	return s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "~/") || strings.ContainsRune(s, '/') || strings.ContainsRune(s, '\\')
}

func autoReadPathAllowed(root, candidate string, isProtected func(string) bool) bool {
	if candidate == "~" || strings.HasPrefix(candidate, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		candidate = filepath.Join(home, strings.TrimPrefix(candidate, "~"))
	}
	path := candidate
	if !filepath.IsAbs(path) {
		// Windows does not report "/c/x", "\x", or "C:x" as absolute, but the
		// shell can resolve them outside the workspace. Do not join them.
		if filepath.VolumeName(path) != "" || strings.HasPrefix(filepath.ToSlash(path), "/") {
			return false
		}
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if isProtected != nil && isProtected(path) {
		return false
	}
	// Resolve symlinks as well as textual traversal. A link inside the
	// workspace must not turn a silent read into an outside read.
	_, err = core.ConfinePath(root, path)
	return err == nil
}
