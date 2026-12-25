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
	cmds map[*trackedProcess]struct{}
}{cmds: map[*trackedProcess]struct{}{}}

type trackedProcess struct {
	cancel context.CancelFunc
}

func trackProcessTree(cancel context.CancelFunc) func() {
	p := &trackedProcess{cancel: cancel}
	activeProcesses.Lock()
	activeProcesses.cmds[p] = struct{}{}
	activeProcesses.Unlock()
	return func() {
		activeProcesses.Lock()
		delete(activeProcesses.cmds, p)
		activeProcesses.Unlock()
	}
}

func terminateActiveProcessTrees() {
	activeProcesses.Lock()
	processes := make([]*trackedProcess, 0, len(activeProcesses.cmds))
	for p := range activeProcesses.cmds {
		processes = append(processes, p)
	}
	activeProcesses.Unlock()
	for _, p := range processes {
		if p.cancel != nil {
			p.cancel()
		}
	}
}
