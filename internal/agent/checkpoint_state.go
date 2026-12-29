// Checkpoint history is session-scoped state. SessionController owns the
// authoritative list. The package-level functions below are compatibility
// adapters for the terminal REPL and older tests; new code must use the
// controller methods.
package agent

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/davasorus/computah/internal/core"
)

type checkpoint struct {
	turn   int
	hash   string // snapshot commit, empty when checkpoint could not be created
	head   string // HEAD at checkpoint time
	prompt string // first words of the user prompt that followed
	at     time.Time
}

type checkpointState struct {
	items []checkpoint
}

func checkpointDisabled() bool {
	return runtimeCheckpointsOff()
}

func takeCheckpointIntoWithPolicy(rt *Runtime, state *checkpointState, root, prompt string) {
	if state == nil || rt.CheckpointsOff() || !inGitRepo(root) {
		return
	}
	takeCheckpointIntoState(state, root, prompt)
}

func takeCheckpointInto(state *checkpointState, root, prompt string) {
	if state == nil || checkpointDisabled() || !inGitRepo(root) {
		return
	}
	takeCheckpointIntoState(state, root, prompt)
}

func takeCheckpointIntoState(state *checkpointState, root, prompt string) {
	hash, err := gitRun(root, "stash", "create", fmt.Sprintf("agent checkpoint turn %d", len(state.items)+1))
	if err != nil {
		return
	}
	hash = parseGitObjectID(hash)
	head, _ := gitRead(root, "rev-parse", "HEAD")
	head = parseGitObjectID(head)
	if len(prompt) > 50 {
		prompt = prompt[:50] + "…"
	}
	state.items = append(state.items, checkpoint{
		turn:   len(state.items) + 1,
		hash:   hash,
		head:   head,
		prompt: prompt,
		at:     time.Now(),
	})
}

func checkpointList(state *checkpointState) []checkpoint {
	if state == nil {
		return nil
	}
	return append([]checkpoint(nil), state.items...)
}

func clearCheckpointState(state *checkpointState) {
	if state != nil {
		state.items = nil
	}
}

// Compatibility globals for the terminal REPL and tests. They are process-level
// state, so tests that use them must not run in parallel.
var checkpoints []checkpoint

// checkpointsOff is retained as a compatibility mirror. The authoritative
// process-level setting is guarded by runtimeConfigMu in runtime_state.go.
var checkpointsOff bool

func takeCheckpoint(root, prompt string) {
	state := &checkpointState{items: checkpoints}
	takeCheckpointInto(state, root, prompt)
	checkpoints = state.items
}

// rewindFromCheckpoints implements /rewind: pick a checkpoint, confirm,
// restore. It uses the process-level terminal interactor for compatibility.
// Frontends must call rewindFromCheckpointsWith with their own Interactor.
func rewindFromCheckpoints(root string, items []checkpoint) {
	rewindFromCheckpointsWith(terminalInteractor{}, root, items)
}

func rewindFromCheckpointsWith(in Interactor, root string, items []checkpoint) {
	if len(items) == 0 {
		core.EmitStatus("no-checkpoints")
		return
	}
	core.EmitStatus("checkpoints (tree state BEFORE each turn):")
	start := 0
	if len(items) > 20 {
		start = len(items) - 20
	}
	options := make([]string, 0, len(items)-start)
	for _, c := range items[start:] {
		state := c.hash[:min(8, len(c.hash))]
		if c.hash == "" {
			state = "clean"
		}
		options = append(options, fmt.Sprintf("%s  %-8s  %q", c.at.Format("15:04:05"), state, c.prompt))
	}
	idx, ok := in.Choose(context.Background(), "rewind to which? (Enter to cancel) ", options)
	if !ok {
		return
	}
	n := start + idx
	restoreCheckpointWith(in, root, items[n])
}

// restoreCheckpoint restores the captured tree. A clean tree has no stash
// commit, so restore its recorded HEAD instead of whatever HEAD is current.
func restoreCheckpoint(root string, c checkpoint) {
	restoreCheckpointWith(terminalInteractor{}, root, c)
}

func restoreCheckpointWith(in Interactor, root string, c checkpoint) {
	if !in.Confirm(context.Background(), fmt.Sprintf("restore tracked files to the state before turn %d? Uncommitted changes since will be lost. [y/N] ", c.turn)) {
		core.EmitStatus("(cancelled)")
		return
	}
	if c.hash != "" {
		if out, err := gitRun(root, "checkout", c.hash, "--", "."); err != nil {
			core.EmitError("rewind failed: " + out)
			return
		}
		// checkout <hash> -- . also stages the restored content; unstage so
		// the tree looks like a normal edited state, not a half-commit.
		_, _ = gitRun(root, "reset", "-q")
	} else if c.head != "" {
		if out, err := gitRun(root, "checkout", c.head, "--", "."); err != nil {
			core.EmitError("rewind failed: " + out)
			return
		}
		_, _ = gitRun(root, "reset", "-q")
	} else {
		core.EmitError("rewind failed: checkpoint has no recorded tree")
		return
	}
	core.EmitStatus("rewound tracked files to the state before turn " + strconv.Itoa(c.turn))
	core.EmitLineC(cDim, "(files CREATED after that checkpoint still exist — they were untracked; check git status)")
	core.EmitLineC(cDim, "note: the conversation still describes the newer state — consider telling the model what you rewound, or /compact")
}
