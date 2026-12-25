package agent

import (
	"context"
	"sync"
)

// Command-tool and MCP child contexts are registered so frontend shutdown
// can cancel their process trees even when the caller's own context path is
// not directly derived from the runtime.
var activeProcesses = struct {
	sync.Mutex
	cancels map[uint64]context.CancelFunc
	next    uint64
}{cancels: map[uint64]context.CancelFunc{}}

func trackProcessTree(cancel context.CancelFunc) func() {
	activeProcesses.Lock()
	activeProcesses.next++
	id := activeProcesses.next
	activeProcesses.cancels[id] = cancel
	activeProcesses.Unlock()
	return func() {
		activeProcesses.Lock()
		delete(activeProcesses.cancels, id)
		activeProcesses.Unlock()
	}
}

func terminateActiveProcessTrees() {
	activeProcesses.Lock()
	cancels := make([]context.CancelFunc, 0, len(activeProcesses.cancels))
	for _, cancel := range activeProcesses.cancels {
		cancels = append(cancels, cancel)
	}
	activeProcesses.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
}
