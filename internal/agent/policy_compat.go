package agent

import "github.com/davasorus/computah/internal/policy"

// protectedPatterns is the legacy mutable pattern list. Startup appends
// configured patterns to the defaults.
var protectedPatterns = append([]string(nil), policy.DefaultProtectedPatterns...)

// isProtected reports whether rel matches a protected pattern.
func isProtected(rel string) bool {
	return policy.IsProtected(rel, protectedPatterns)
}

// allowRuleSafe reports whether a prefix rule names a conservative read-only
// command family.
func allowRuleSafe(rule allowRule) bool {
	return policy.AllowRuleSafe(rule.Value)
}

// safeReadOnlyCommand reports whether command remains non-mutating when run
// unattended.
func safeReadOnlyCommand(command string) bool {
	return policy.SafeReadOnlyCommand(command)
}
