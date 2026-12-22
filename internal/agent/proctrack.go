package agent

import (
	"os/exec"
	"sync"
)

// activeProcesses tracks command-tool and MCP child process trees so frontend
// shutdown can terminate them even when their own context is not derived from
// the runtime.
var activeProcesses = struct {
	sync.Mutex
	cmds map[*exec.Cmd]struct{}
}{cmds: map[*exec.Cmd]struct{}{}}

func trackProcessTree(cmd *exec.Cmd) func() {
	activeProcesses.Lock()
	activeProcesses.cmds[cmd] = struct{}{}
	activeProcesses.Unlock()
	return func() {
		activeProcesses.Lock()
		delete(activeProcesses.cmds, cmd)
		activeProcesses.Unlock()
	}
}

func terminateActiveProcessTrees() {
	activeProcesses.Lock()
	defer activeProcesses.Unlock()
	for cmd := range activeProcesses.cmds {
		killProcessTree(cmd)
	}
}
