// Compatibility wrapper for the original read-only command surface.
//
// The command implementations now live in the registry (commands_builtin.go).
// RunInfoCommand keeps the old exported entry point for the web package and
// tests while dispatching only commands that are read-only in the legacy
// sense. Stateful commands report handled=false here; callers use
// SessionController.RunCommand or DispatchCommand for the full table.
package agent

import "strings"

// infoCommands is the read-only subset that keeps its historical signature.
var infoCommands = map[string]bool{
	"/help": true, "/tools": true, "/stats": true, "/budget": true,
	"/context": true, "/models": true, "/tree": true, "/sessions": true,
	"/todos": true, "/effort": true, "/agents": true,
}

// isInfoCommand reports whether cmd (first word) is a read-only command.
func isInfoCommand(cmd string) bool {
	fields := strings.Fields(strings.TrimSpace(cmd))
	if len(fields) == 0 {
		return false
	}
	return infoCommands[fields[0]]
}

// RunInfoCommand executes a read-only command and returns (output, handled).
// It uses a throwaway controller with the supplied view state so the legacy
// signature stays intact for web tests and the headless compatibility path.
func RunInfoCommand(cmd, baseURL, model string, messages []Message, st *SessionStore) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(cmd))
	if len(fields) == 0 || !infoCommands[fields[0]] {
		return "", false
	}
	// /effort with an argument mutates process state: leave it to the caller.
	if fields[0] == "/effort" && len(fields) > 1 {
		return "", false
	}
	ctrl := NewSessionController(baseURL, model, &Sandbox{}, st, messages)
	out, handled, err := DispatchCommand(nil, ctrl, DeclinedInteractor{}, cmd)
	if err != nil {
		return "", true
	}
	return out, handled
}

// helpText is retained for tests that assert the old call shape.
func helpText() string { return HelpText() }

// renderEffort reports the current reasoning-effort configuration.
func renderEffort() string {
	normal, plan := runtimeEfforts()
	if normal == "" {
		normal = reasoningEffort
	}
	if plan == "" {
		plan = planReasoningEffort
	}
	if normal == "" {
		normal = "(model default)"
	}
	if plan == "" {
		plan = "(same as normal)"
	}
	return "reasoning effort: " + normal + " · plan mode: " + plan + "\n"
}
