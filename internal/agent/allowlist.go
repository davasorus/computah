// Approval rules for run_command and command tools.
//
// The legacy allowlist stored one line per approved token: approving
// "go test ./..." silently approved every later "go " command. Rules now
// default to an EXACT normalized command. A prefix rule requires a trailing
// "*" marker, which keeps the caller's intent explicit.
//
// File format, one rule per line:
//
//	go test ./...        exact command
//	go test *            prefix "go test "
//	@go run ./cmd/app    legacy exact rule (explicit migration marker)
//
// Blank lines, "#" comments, duplicate rules, and invalid rules are ignored.
// Writes use an atomic replace so a concurrent reader never sees a partial
// file. Reads happen per check, so edits in another terminal apply at once.
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	allowKindExact  = "exact"
	allowKindPrefix = "prefix"
)

// allowRule is a structured approval rule. Prefix matches only when Prefix is
// true and the candidate begins with Value plus a space.
type allowRule struct {
	Kind  string
	Value string
	// Scope limits a rule to one working directory. Empty means global,
	// which is intended for hand-written /allow entries. Rules created by
	// "always" approval always carry the directory the user approved.
	Scope string
}

func (r allowRule) String() string {
	body := r.Value
	if r.Kind == allowKindPrefix {
		body += "*"
	}
	if r.Scope != "" {
		body += "\t" + r.Scope
	}
	return body
}

// describe returns the durable rule text shown in approval prompts.
func (r allowRule) describe() string {
	where := "in " + r.Scope
	if r.Scope == "" {
		where = "in any working directory"
	}
	if r.Kind == allowKindPrefix {
		return fmt.Sprintf("%q %s (prefix: every command starting with %q)", r.Value+"*", where, r.Value)
	}
	return fmt.Sprintf("%q %s (exact command)", r.Value, where)
}

func normalizeCommand(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// parseAllowRule parses one allowlist entry. A trailing "*" creates a prefix
// rule; "@" marks an already-explicit command; everything else is exact.
// Prefix rules must be provably safe at parse time so a hand-edited file can
// not bypass the /allow restriction on broad command prefixes.
func parseAllowRule(line string) (allowRule, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return allowRule{}, fmt.Errorf("empty")
	}
	var scope string
	if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 {
		line = strings.TrimSpace(parts[0])
		scope = strings.TrimSpace(parts[1])
	}
	explicit := strings.HasPrefix(line, "@")
	line = strings.TrimSpace(strings.TrimPrefix(line, "@"))
	prefix := strings.HasSuffix(line, "*")
	line = strings.TrimSpace(strings.TrimSuffix(line, "*"))
	line = normalizeCommand(line)
	if line == "" {
		return allowRule{}, fmt.Errorf("empty rule")
	}
	if strings.ContainsAny(line, ";|`<>\n$(&") || strings.Contains(line, "*") {
		return allowRule{}, fmt.Errorf("rule contains shell metacharacters")
	}
	if prefix && len(line) < 2 {
		return allowRule{}, fmt.Errorf("prefix is too short")
	}
	kind := allowKindExact
	if prefix {
		kind = allowKindPrefix
	}
	_ = explicit // accepted for compatibility; exact is the default.
	rule := allowRule{Kind: kind, Value: line, Scope: scope}
	if prefix && !allowRuleSafe(rule) {
		return allowRule{}, fmt.Errorf("prefix rule is not on the safe command list")
	}
	return rule, nil
}

// allowRuleMatches reports whether rule covers cmd in dir. Both commands are
// normalized first. A scoped rule never matches a different directory.
func allowRuleMatches(rule allowRule, cmd, dir string) bool {
	if rule.Scope != "" && canonicalScope(rule.Scope) != canonicalScope(dir) {
		return false
	}
	cmd = normalizeCommand(cmd)
	if cmd == "" {
		return false
	}
	switch rule.Kind {
	case allowKindExact:
		return cmd == rule.Value
	case allowKindPrefix:
		if cmd != rule.Value && !strings.HasPrefix(cmd, rule.Value+" ") {
			return false
		}
		// The rule was safe when it was saved, but the candidate's
		// trailing arguments also have to be safe. Otherwise "rg *"
		// would auto-approve "rg --pre <program> pattern".
		return safeReadOnlyCommand(cmd)
	default:
		return false
	}
}

func canonicalScope(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

func allowFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".agent", "allow.txt")
}

func parseAllowRules(data string) []allowRule {
	var out []allowRule
	seen := map[string]bool{}
	for _, raw := range strings.Split(data, "\n") {
		rule, err := parseAllowRule(raw)
		if err != nil {
			continue
		}
		key := rule.Kind + "\x00" + rule.Value + "\x00" + rule.Scope
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, rule)
	}
	return out
}

func userAllowRules() []allowRule {
	path := allowFile()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseAllowRules(string(data))
}

func writeAllowRules(rules []allowRule) string {
	path := allowFile()
	if path == "" {
		return "cannot locate home directory; allowlist file unavailable"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err.Error()
	}
	var b strings.Builder
	for _, rule := range rules {
		b.WriteString(rule.String())
		b.WriteByte('\n')
	}
	if err := writeAtomic(path, []byte(b.String())); err != nil {
		return err.Error()
	}
	return ""
}

// allowRuleSafe reports whether a prefix rule names a conservative read-only
// command family. Candidate arguments are checked again at match time because
// an approved prefix must not make an unsafe trailing option auto-approvable.
func allowRuleSafe(rule allowRule) bool {
	words, ok := splitShellWords(rule.Value)
	if !ok || len(words) == 0 {
		return false
	}
	if len(words) > 1 && !safeReadOnlyCommand(rule.Value) {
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

// longOptionAbbrev reports whether arg is a getopt/clap-style abbreviation of
// the long option name: a prefix of at least min characters, optionally
// followed by "=value". Exact matches always count.
func longOptionAbbrev(arg, name string, min int) bool {
	if !strings.HasPrefix(arg, "--") {
		return false
	}
	body := strings.TrimPrefix(arg, "--")
	if i := strings.IndexByte(body, '='); i >= 0 {
		body = body[:i]
	}
	if len(body) < min || len(body) > len(name) {
		return false
	}
	return strings.HasPrefix(name, body)
}

// shortOptionClusterHas reports whether arg is a single-dash option cluster
// that contains one of flags. It catches "-Cm" and "-mfoo" forms that an
// exact-option check misses.
func shortOptionClusterHas(arg string, flags ...byte) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for i := 1; i < len(arg); i++ {
		for _, flag := range flags {
			if arg[i] == flag {
				return true
			}
		}
	}
	return false
}

// safeReadOnlyCommand reports whether command remains non-mutating when run
// unattended. It applies to commands that are only read-only for some argv.
func safeReadOnlyCommand(command string) bool {
	words, ok := splitShellWords(command)
	if !ok || len(words) == 0 {
		return false
	}
	switch words[0] {
	case "rg":
		for _, arg := range words[1:] {
			// clap infers long options, so unique abbreviations such as
			// --hostname-b also select the dangerous option. "--pre"
			// has shorter ambiguous abbreviations, which clap rejects.
			if arg == "--pre" || strings.HasPrefix(arg, "--pre=") ||
				longOptionAbbrev(arg, "hostname-bin", 2) {
				return false
			}
		}
		return true
	case "tree":
		for _, arg := range words[1:] {
			if shortOptionClusterHas(arg, 'o') || longOptionAbbrev(arg, "output", 1) {
				return false
			}
		}
		return true
	case "file":
		for _, arg := range words[1:] {
			// -m and -C write compiled magic when combined. -c only
			// prints debug data, but keep the old conservative block.
			if shortOptionClusterHas(arg, 'm', 'c', 'C') ||
				longOptionAbbrev(arg, "magic-file", 1) ||
				longOptionAbbrev(arg, "compile", 2) {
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

// appendAllowRule adds a rule unless it already exists.
func appendAllowRule(rule allowRule) string {
	if rule.Kind == allowKindPrefix && !allowRuleSafe(rule) {
		return fmt.Sprintf("prefix rule %q is not on the safe command list; use an exact rule", rule.String())
	}
	rules := userAllowRules()
	for _, existing := range rules {
		if existing == rule {
			return ""
		}
	}
	return writeAllowRules(append(rules, rule))
}

// appendExactAllow stores a rule for one exact normalized command and the
// working directory it was approved in.
func appendExactAllow(cmd, dir string) string {
	rule, err := parseAllowRule(normalizeCommand(cmd))
	if err != nil {
		return "cannot add allow rule: " + err.Error()
	}
	rule.Kind = allowKindExact
	rule.Scope = canonicalScope(dir)
	return appendAllowRule(rule)
}

// appendAllow adds a rule from /allow syntax and reports the parsed rule.
func appendAllow(entry string) string {
	rule, err := parseAllowRule(entry)
	if err != nil {
		return err.Error()
	}
	if rule.Scope == "" {
		rule.Scope = canonicalScope(curRoot)
	}
	return appendAllowRule(rule)
}

// revokeAllowRule removes the one-based user rule shown by /allow.
func revokeAllowRule(n int) (allowRule, string) {
	rules := userAllowRules()
	if n < 1 || n > len(rules) {
		return allowRule{}, fmt.Sprintf("rule %d not found", n)
	}
	rule := rules[n-1]
	if err := writeAllowRules(append(rules[:n-1], rules[n:]...)); err != "" {
		return allowRule{}, err
	}
	return rule, ""
}

func userAllowMatchIn(cmd, dir string) (allowRule, bool) {
	for _, rule := range userAllowRules() {
		if allowRuleMatches(rule, cmd, dir) {
			return rule, true
		}
	}
	return allowRule{}, false
}
