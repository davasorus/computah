// One slash-command registry for every frontend.
//
// Commands used to live in five places: RunInfoCommand, SessionController.RunCommand,
// the REPL fallback chain, replCommands, and helpText. They diverged (ENG-14,
// TUI-2). This file is the single source of truth: help, tab completion, and
// dispatch all read the same table. A command that asks a question uses the
// frontend's Interactor, so /commit, /rewind, /resume, and /allow work in the
// REPL, the TUI, and any future frontend without direct terminal reads.
package agent

import (
	"context"
	"sort"
	"strings"
	"sync"
)

// Capability declares where a command can run. The registry rejects a
// command in a frontend that does not supply the needed capability.
type Capability int

const (
	// CapNone marks a command that works in every frontend.
	CapNone Capability = iota
	// CapTerminal marks a command that replaces the process or needs a real
	// terminal outside the frontend's control (for example /reload).
	CapTerminal
)

// Interactor is the frontend's way to ask the user a question during a
// command. Frontends implement it; commands never read terminal input
// directly. Implementations must be safe to call from the command's
// goroutine and must honor ctx cancellation.
type Interactor interface {
	// Text asks for one free-form line. ok is false when the user cancels.
	Text(ctx context.Context, prompt string) (string, bool)
	// Confirm asks a yes/no question. The default is no.
	Confirm(ctx context.Context, prompt string) bool
	// Choose asks the user to pick one of options. It returns a zero-based
	// index, or -1 with ok=false when the user cancels.
	Choose(ctx context.Context, prompt string, options []string) (int, bool)
}

// CommandContext is the state every command can use. The controller owns
// transcript mutation; the interactor owns user questions.
type CommandContext struct {
	Controller *SessionController
	Interactor Interactor
	Context    context.Context

	currentCommand string
}

// Command is one slash-command registration. Name has no leading slash.
// Run returns output for the frontend to render. A handled command that
// needs no output returns an empty string.
type Command struct {
	Name   string
	Usage  string
	Help   string
	Needs  Capability
	Custom bool // loaded from a user template, not a built-in
	Run    func(*CommandContext, string) (string, error)
}

var commandRegistry = struct {
	sync.RWMutex
	commands map[string]Command
}{commands: map[string]Command{}}

// RegisterCommand adds or replaces a command. Built-ins register at init;
// custom template commands register when loaded. A custom command must not
// shadow a built-in.
func RegisterCommand(cmd Command) {
	if cmd.Name == "" || cmd.Run == nil {
		return
	}
	commandRegistry.Lock()
	commandRegistry.commands[cmd.Name] = cmd
	commandRegistry.Unlock()
}

// LookupCommand resolves a command name without the leading slash.
func LookupCommand(name string) (Command, bool) {
	commandRegistry.RLock()
	defer commandRegistry.RUnlock()
	cmd, ok := commandRegistry.commands[name]
	return cmd, ok
}

// Commands returns a stable snapshot of registered commands, ordered by name.
func Commands() []Command {
	commandRegistry.RLock()
	out := make([]Command, 0, len(commandRegistry.commands))
	for _, cmd := range commandRegistry.commands {
		out = append(out, cmd)
	}
	commandRegistry.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// CommandNames returns the slash-prefixed names of commands available in a
// frontend with the given capability. Completion and help both use it.
func CommandNames(cap Capability) []string {
	cmds := Commands()
	out := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		if cmd.Needs > cap {
			continue
		}
		out = append(out, "/"+cmd.Name)
	}
	return out
}

// DispatchCommand runs a slash-command line. It returns handled=false when
// the input is not a registered command. args preserves everything after the
// command name, trimmed. The caller renders the returned output.
func DispatchCommand(ctx context.Context, c *SessionController, in Interactor, input string) (string, bool, error) {
	name, args := splitCommand(input)
	if name == "" {
		return "", false, nil
	}
	cmd, ok := LookupCommand(name)
	if !ok {
		return "", false, nil
	}
	if in == nil {
		in = terminalInteractor{}
	}
	cc := &CommandContext{Controller: c, Interactor: in, Context: ctx, currentCommand: name}
	out, err := cmd.Run(cc, args)
	return out, true, err
}

// splitCommand separates "/name rest of line" into name and args.
func splitCommand(input string) (string, string) {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "/") {
		return "", ""
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	return name, strings.TrimSpace(args)
}

// HelpText renders the command list from the registry. One table drives help.
func HelpText() string {
	var b strings.Builder
	b.WriteString("commands:")
	for _, cmd := range Commands() {
		b.WriteString(" /" + cmd.Name)
		if cmd.Usage != "" {
			b.WriteString(" " + cmd.Usage)
		}
	}
	b.WriteString("\n")
	b.WriteString("input: Tab completes /commands and paths · ↑/↓ history · !cmd runs shell · @path attaches a file · \"\"\" opens multi-line\n")
	return b.String()
}

// CommandHelp returns the one-line help for a command, if registered.
func CommandHelp(name string) (string, bool) {
	cmd, ok := LookupCommand(strings.TrimPrefix(name, "/"))
	if !ok {
		return "", false
	}
	return cmd.Help, true
}

// commandSnapshot captures registry state for tests that load custom commands.
type commandSnapshot map[string]Command

func snapshotCommands() commandSnapshot {
	commandRegistry.RLock()
	defer commandRegistry.RUnlock()
	out := make(commandSnapshot, len(commandRegistry.commands))
	for k, v := range commandRegistry.commands {
		out[k] = v
	}
	return out
}

func restoreCommands(s commandSnapshot) {
	commandRegistry.Lock()
	commandRegistry.commands = make(map[string]Command, len(s))
	for k, v := range s {
		commandRegistry.commands[k] = v
	}
	commandRegistry.Unlock()
}
