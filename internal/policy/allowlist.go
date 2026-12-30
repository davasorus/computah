// Allowlist rule parsing, matching, and storage. Rules default to an EXACT
// normalized command. A prefix rule requires a trailing "*" marker, which keeps
// the caller's intent explicit.
//
// File format, one rule per line:
//
//	go test ./...        exact command
//	go test *            prefix "go test "
//	@make build          exact command beginning with a literal "@"
//	@#note               exact command beginning with a literal "#"
//	@echo done*          exact command ending with a literal "*"
//
// Blank lines, "#" comments, duplicate rules, and invalid rules are ignored.
// Writes use an atomic replace so a concurrent reader never sees a partial
// file. Reads happen per check, so edits in another terminal apply at once.
package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// AllowKindExact matches one complete normalized command.
	AllowKindExact = "exact"
	// AllowKindPrefix matches a safe command family and its arguments.
	AllowKindPrefix = "prefix"
)

// AllowRule is a structured approval rule. Prefix matches only when Kind is
// AllowKindPrefix and the candidate begins with Value plus a space.
type AllowRule struct {
	Kind  string
	Value string
	// Scope limits a rule to one working directory. Empty means global,
	// which is intended for hand-written /allow entries. Rules created by
	// "always" approval always carry the directory the user approved.
	Scope string
}

func (r AllowRule) String() string {
	body := r.Value
	if r.Kind == AllowKindPrefix {
		body += "*"
	} else if exactNeedsLiteralMarker(body) {
		// Keep exact values that look like rule syntax stable when the
		// line is read back.
		body = "@" + body
	}
	if r.Scope != "" {
		body += "\t" + r.Scope
	}
	return body
}

// exactNeedsLiteralMarker reports whether an exact value needs the "@"
// literal marker to round-trip through the line format. A leading "@" would
// be consumed as that marker, a leading "#" starts a comment, and a
// trailing "*" becomes a prefix marker.
func exactNeedsLiteralMarker(value string) bool {
	return strings.HasPrefix(value, "@") ||
		strings.HasPrefix(value, "#") ||
		strings.HasSuffix(value, "*")
}

// Describe returns the durable rule text shown in approval prompts.
func (r AllowRule) Describe() string {
	where := "in " + r.Scope
	if r.Scope == "" {
		where = "in any working directory"
	}
	if r.Kind == AllowKindPrefix {
		return fmt.Sprintf("%q %s (prefix: every command starting with %q)", r.Value+"*", where, r.Value)
	}
	return fmt.Sprintf("%q %s (exact command)", r.Value, where)
}

// NormalizeCommand collapses whitespace so equivalent commands compare equal.
func NormalizeCommand(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// ParseAllowRule parses one allowlist entry. A trailing "*" creates a prefix
// rule; everything else is exact. A leading "@" marks a literal exact value
// so rule-like text (a trailing "*", a leading "@" or "#") round-trips.
// Prefix rules must be provably safe at parse time so a hand-edited file can
// not bypass the /allow restriction on broad command prefixes. Exact rules
// may contain shell syntax: an exact rule authorizes only the complete
// command the user approved.
func ParseAllowRule(line string) (AllowRule, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return AllowRule{}, fmt.Errorf("empty")
	}
	// This file stores one rule per line, so a multi-line command cannot
	// round-trip without changing its meaning.
	if strings.ContainsAny(line, "\r\n") {
		return AllowRule{}, fmt.Errorf("multi-line rule")
	}
	var scope string
	if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 {
		line = strings.TrimSpace(parts[0])
		scope = strings.TrimSpace(parts[1])
	}
	if strings.HasPrefix(line, "@") {
		value := NormalizeCommand(strings.TrimSpace(line[1:]))
		if value == "" {
			return AllowRule{}, fmt.Errorf("empty rule")
		}
		return AllowRule{Kind: AllowKindExact, Value: value, Scope: scope}, nil
	}
	prefix := strings.HasSuffix(line, "*")
	line = strings.TrimSpace(strings.TrimSuffix(line, "*"))
	line = NormalizeCommand(line)
	if line == "" {
		return AllowRule{}, fmt.Errorf("empty rule")
	}
	if !prefix {
		// Exact rules are literal command strings. They cannot authorize a
		// different command, so shell operators and globs are safe here.
		return AllowRule{Kind: AllowKindExact, Value: line, Scope: scope}, nil
	}
	if len(line) < 2 {
		return AllowRule{}, fmt.Errorf("prefix is too short")
	}
	if strings.ContainsAny(line, ";|`<>\n$(&") || strings.Contains(line, "*") {
		return AllowRule{}, fmt.Errorf("rule contains shell metacharacters")
	}
	rule := AllowRule{Kind: AllowKindPrefix, Value: line, Scope: scope}
	if !AllowRuleSafe(rule.Value) {
		return AllowRule{}, fmt.Errorf("prefix rule is not on the safe command list")
	}
	return rule, nil
}

// AllowRuleMatches reports whether rule covers cmd in dir. Both commands are
// normalized first. A scoped rule never matches a different directory.
func AllowRuleMatches(rule AllowRule, cmd, dir string) bool {
	if rule.Scope != "" && CanonicalScope(rule.Scope) != CanonicalScope(dir) {
		return false
	}
	if strings.ContainsAny(cmd, "\r\n") {
		return false // no stored rule can represent a multi-line command
	}
	cmd = NormalizeCommand(cmd)
	if cmd == "" {
		return false
	}
	switch rule.Kind {
	case AllowKindExact:
		return cmd == rule.Value
	case AllowKindPrefix:
		if cmd != rule.Value && !strings.HasPrefix(cmd, rule.Value+" ") {
			return false
		}
		// The rule was safe when it was saved, but the candidate's
		// trailing arguments also have to be safe. Otherwise "rg *"
		// would auto-approve "rg --pre <program> pattern".
		return SafeReadOnlyCommand(cmd)
	default:
		return false
	}
}

// MatchAllowRules returns the first rule that covers cmd in dir.
func MatchAllowRules(rules []AllowRule, cmd, dir string) (AllowRule, bool) {
	for _, rule := range rules {
		if AllowRuleMatches(rule, cmd, dir) {
			return rule, true
		}
	}
	return AllowRule{}, false
}

// CanonicalScope returns the absolute, symlink-resolved form of dir.
func CanonicalScope(dir string) string {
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

// AllowFile returns the user allowlist path, or "" when the home directory is
// unavailable.
func AllowFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".agent", "allow.txt")
}

// ParseAllowRules parses one rule per line and removes duplicates.
func ParseAllowRules(data string) []AllowRule {
	var out []AllowRule
	seen := map[string]bool{}
	for _, raw := range strings.Split(data, "\n") {
		rule, err := ParseAllowRule(raw)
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

// UserAllowRules reads the user allowlist. A missing or unreadable file
// produces no rules.
func UserAllowRules() []AllowRule {
	path := AllowFile()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return ParseAllowRules(string(data))
}

// WriteAllowRules replaces the user allowlist and returns an error message.
func WriteAllowRules(rules []AllowRule) string {
	path := AllowFile()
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
	if err := writeAllowFileAtomic(path, []byte(b.String())); err != nil {
		return err.Error()
	}
	return ""
}

// writeAllowFileAtomic writes the allowlist without following a symlink at the
// target. The temporary file lives in the target directory so the final
// rename is atomic.
func writeAllowFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to modify symlink %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to modify non-regular file %s", path)
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agent-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// AppendAllowRule adds a rule unless it already exists.
func AppendAllowRule(rule AllowRule) string {
	if rule.Kind == AllowKindPrefix && !AllowRuleSafe(rule.Value) {
		return fmt.Sprintf("prefix rule %q is not on the safe command list; use an exact rule", rule.String())
	}
	rules := UserAllowRules()
	for _, existing := range rules {
		if existing == rule {
			return ""
		}
	}
	return WriteAllowRules(append(rules, rule))
}

// AppendExactAllow stores a rule for one exact normalized command and the
// working directory it was approved in. It does not parse /allow syntax: the
// complete command string is literal, including shell operators, globs, a
// trailing "*", or a leading "@".
func AppendExactAllow(cmd, dir string) string {
	if strings.ContainsAny(cmd, "\r\n") {
		return "cannot add allow rule: multi-line commands cannot be stored"
	}
	value := NormalizeCommand(cmd)
	if value == "" {
		return "cannot add allow rule: empty command"
	}
	rule := AllowRule{
		Kind:  AllowKindExact,
		Value: value,
		Scope: CanonicalScope(dir),
	}
	return AppendAllowRule(rule)
}

// RevokeAllowRule removes the one-based user rule shown by /allow.
func RevokeAllowRule(n int) (AllowRule, string) {
	rules := UserAllowRules()
	if n < 1 || n > len(rules) {
		return AllowRule{}, fmt.Sprintf("rule %d not found", n)
	}
	rule := rules[n-1]
	if msg := WriteAllowRules(append(rules[:n-1], rules[n:]...)); msg != "" {
		return AllowRule{}, msg
	}
	return rule, ""
}
