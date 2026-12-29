// Turn-scoped ownership. The Tool handler signature is deliberately small
// (Sandbox, args), so the active Runtime and Session travel through the
// tool context. Turn state still moves as values; this is not global storage.
package agent

import "context"

type runtimeContextKey struct{}
type sessionContextKey struct{}

// withSessionContext attaches the active runtime and session to a turn
// context. Tool dispatch and MCP callbacks read it through the helpers below.
func withSessionContext(ctx context.Context, rt *Runtime, s *Session) context.Context {
	if ctx == nil {
		ctx = RuntimeContext()
	}
	if rt != nil {
		ctx = context.WithValue(ctx, runtimeContextKey{}, rt)
	}
	if s != nil {
		ctx = context.WithValue(ctx, sessionContextKey{}, s)
	}
	return ctx
}

// RuntimeFromContext returns the Runtime for the current turn. It falls back
// to the process default so legacy callers keep working.
func RuntimeFromContext(ctx context.Context) *Runtime {
	if ctx != nil {
		if rt, ok := ctx.Value(runtimeContextKey{}).(*Runtime); ok && rt != nil {
			return rt
		}
	}
	return DefaultRuntime()
}

// SessionFromContext returns the Session for the current turn. It falls back
// to the compatibility session used by the legacy APIs.
func SessionFromContext(ctx context.Context) *Session {
	if ctx != nil {
		if s, ok := ctx.Value(sessionContextKey{}).(*Session); ok && s != nil {
			return s
		}
	}
	return compatSession
}
