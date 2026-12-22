package agent

import (
	"context"
	"sync"
	"time"
)

// lifecycleState owns the cancellation boundary for the active frontend
// session. Model requests and spawned command work derive from this context.
// A frontend shutdown calls CancelRuntime, then waits for its owner
// goroutine before it persists state and returns.
var lifecycleState struct {
	mu     sync.RWMutex
	ctx    context.Context
	cancel context.CancelFunc
}

// StartRuntime creates a fresh session cancellation boundary and cancels any
// prior boundary. Tests use it to reset global lifecycle state. Frontends use
// EnsureRuntime so an MCP session started by the engine keeps the same
// cancellation parent.
func StartRuntime() (context.Context, context.CancelFunc) {
	lifecycleState.mu.Lock()
	ctx, cancel := startRuntimeLocked()
	lifecycleState.mu.Unlock()
	return ctx, cancel
}

// EnsureRuntime returns the active cancellation boundary, creating one when
// the process has not started a runtime yet. It never replaces a live runtime.
func EnsureRuntime() (context.Context, context.CancelFunc) {
	lifecycleState.mu.Lock()
	defer lifecycleState.mu.Unlock()
	if lifecycleState.ctx != nil && lifecycleState.ctx.Err() == nil {
		return lifecycleState.ctx, lifecycleState.cancel
	}
	return startRuntimeLocked()
}

func startRuntimeLocked() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	old := lifecycleState.cancel
	lifecycleState.ctx = ctx
	lifecycleState.cancel = cancel
	if old != nil {
		old()
	}
	return ctx, cancel
}

// RuntimeContext returns the current session cancellation context.
func RuntimeContext() context.Context {
	lifecycleState.mu.RLock()
	defer lifecycleState.mu.RUnlock()
	if lifecycleState.ctx == nil {
		return context.Background()
	}
	return lifecycleState.ctx
}

// RuntimeDone closes when the active frontend starts shutdown.
func RuntimeDone() <-chan struct{} {
	lifecycleState.mu.RLock()
	defer lifecycleState.mu.RUnlock()
	if lifecycleState.ctx == nil {
		return nil
	}
	return lifecycleState.ctx.Done()
}

// RuntimeStopped reports whether shutdown has started.
func RuntimeStopped() bool {
	return RuntimeContext().Err() != nil
}

// CancelRuntime cancels model requests and command process trees. It is safe
// to call more than once.
func CancelRuntime() {
	lifecycleState.mu.RLock()
	cancel := lifecycleState.cancel
	lifecycleState.mu.RUnlock()
	terminateActiveProcessTrees()
	if cancel != nil {
		cancel()
	}
}

// operationContext derives command/tool work from the frontend lifecycle so
// shutdown reaches process trees, HTTP fetches, hooks, and MCP calls.
func operationContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(RuntimeContext(), timeout)
}

// IsRuntimeCancellation reports whether err is the result of the frontend
// stopping rather than a command failure.
func IsRuntimeCancellation(err error) bool {
	return err != nil && RuntimeStopped() && RuntimeContext().Err() == context.Canceled
}
