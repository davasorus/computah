// Approval rule integration. Rule parsing, matching, and durable storage
// live in internal/policy; this file keeps the agent's workspace path policy
// and legacy compatibility wrappers.
package agent

import (
	"strings"

	"github.com/davasorus/computah/internal/policy"
)

const (
	allowKindExact  = policy.AllowKindExact
	allowKindPrefix = policy.AllowKindPrefix
)

// allowRule is a compatibility alias for the policy rule type.
type allowRule = policy.AllowRule

func describeAllowRule(r allowRule) string { return r.Describe() }

func parseAllowRule(line string) (allowRule, error) { return policy.ParseAllowRule(line) }

func canonicalScope(dir string) string { return policy.CanonicalScope(dir) }

func allowFile() string { return policy.AllowFile() }

func userAllowRules() []allowRule { return policy.UserAllowRules() }

// appendAllowRule adds a rule unless it already exists.
func appendAllowRule(rule allowRule) string { return policy.AppendAllowRule(rule) }

// appendExactAllow stores a rule for one exact normalized command and the
// working directory it was approved in.
func appendExactAllow(cmd, dir string) string { return policy.AppendExactAllow(cmd, dir) }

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
func revokeAllowRule(n int) (allowRule, string) { return policy.RevokeAllowRule(n) }

// userAllowAutoApproveIn applies a saved user rule to a command. An exact
// rule is the complete command the user approved, so shell syntax in it is
// intentional and must not disqualify the match. A prefix rule only names a
// command family, so shell chaining, substitution, and redirection still
// disqualify the candidate as a defense-in-depth check.
func userAllowAutoApproveIn(cmd, dir string) (allowRule, bool) {
	rule, ok := policy.MatchAllowRules(userAllowRules(), cmd, dir)
	if !ok {
		return allowRule{}, false
	}
	if rule.Kind == allowKindExact {
		return rule, true
	}
	if !autoReadPathsSafe(cmd, dir) {
		return allowRule{}, false
	}
	if strings.ContainsAny(cmd, ";|`<>\n$(&") {
		return allowRule{}, false
	}
	return rule, true
}
