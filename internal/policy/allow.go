// Package policy owns approval and path-protection decisions shared by the
// agent runtime and its callers. It has no dependency on the agent runtime.
package policy

import "strings"

// AllowRuleSafe reports whether a prefix rule names a conservative read-only
// command family. Candidate arguments are checked again at match time because
// an approved prefix must not make an unsafe trailing option auto-approvable.
func AllowRuleSafe(value string) bool {
	words, ok := SplitShellWords(value)
	if !ok || len(words) == 0 {
		return false
	}
	if len(words) > 1 && !SafeReadOnlyCommand(value) {
		return false
	}
	switch words[0] {
	case "cat", "cut", "df", "du", "echo", "grep", "head", "id", "ls",
		"printf", "pwd", "stat", "tail", "uname", "wc", "which", "whoami":
		return true
	case "file", "rg", "tree":
		return true
	default:
		return false
	}
}

// SafeReadOnlyCommand reports whether command remains non-mutating when run
// unattended. It applies to commands that are only read-only for some argv.
func SafeReadOnlyCommand(command string) bool {
	words, ok := SplitShellWords(command)
	if !ok || len(words) == 0 {
		return false
	}
	switch words[0] {
	case "rg":
		for _, arg := range words[1:] {
			if arg == "--pre" || strings.HasPrefix(arg, "--pre=") ||
				arg == "--hostname-bin" || strings.HasPrefix(arg, "--hostname-bin=") {
				return false
			}
		}
		return true
	case "tree":
		for _, arg := range words[1:] {
			if arg == "-o" || arg == "--output" || strings.HasPrefix(arg, "--output=") ||
				(strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "o")) {
				return false
			}
		}
		return true
	case "file":
		for _, arg := range words[1:] {
			if arg == "-C" || arg == "-c" || arg == "--compile" || arg == "-m" ||
				arg == "--magic-file" || strings.HasPrefix(arg, "--magic-file=") {
				return false
			}
		}
		return true
	case "which":
		for _, arg := range words[1:] {
			if arg == "-a" || arg == "--all" || arg == "--read-alias" || arg == "--read-functions" {
				continue
			}
		}
		return true
	case "cat", "cut", "df", "du", "echo", "grep", "head", "id", "ls",
		"printf", "pwd", "stat", "tail", "uname", "wc", "whoami":
		return true
	default:
		return false
	}
}

// SplitShellWords handles the quoting needed by read-only command checks (for
// example --pretty=format:'%h %s' or a path containing spaces). It performs
// no parameter, command, arithmetic, or pathname expansion. Unbalanced quotes,
// expansion syntax, and shell control operators are rejected.
func SplitShellWords(s string) ([]string, bool) {
	var words []string
	var b strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, b.String())
			b.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', '\t', '\r', '\n':
			flush()
		case '\'':
			inWord = true
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, false
			}
			b.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case '"':
			inWord = true
			i++
			closed := false
			for ; i < len(s); i++ {
				switch s[i] {
				case '"':
					closed = true
				case '\\':
					if i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$' || s[i+1] == '`') {
						i++
						b.WriteByte(s[i])
					} else {
						b.WriteByte(s[i])
					}
				case '$', '`':
					return nil, false
				default:
					b.WriteByte(s[i])
				}
				if closed {
					break
				}
			}
			if !closed {
				return nil, false
			}
		case '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			i++
			b.WriteByte(s[i])
			inWord = true
		default:
			if strings.ContainsRune(";|`<>&()$\"", rune(c)) {
				return nil, false
			}
			b.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words, len(words) > 0
}
