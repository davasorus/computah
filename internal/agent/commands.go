// Custom slash commands — prompt templates as files.
//
// Your recurring runbook-style prompts become commands: a markdown file at
// <repo>/.agent/commands/<name>.md (or ~/.agent/commands/<name>.md for
// personal ones) turns into /<name>. The file body is the prompt; the
// placeholder $ARGUMENTS is replaced with whatever follows the command:
//
//	.agent/commands/migrate.md:
//	  Migrate $ARGUMENTS to the reusable build workflow. Read the current
//	  workflow first, keep OTCOM versioning intact, and verify with a dry run.
//
//	> /migrate proj5
//
// Repo-local commands shadow personal ones of the same name. Built-in
// commands always win — a template can't override /verify. Discovered at
// startup and registered in the same table as built-ins, so /help, Tab
// completion, and dispatch all see them.
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

// customCommands maps name (without slash) → template body.
var customCommands = map[string]string{}

// registerCustomCommand adds a template command to the shared registry.
// Custom commands never replace a built-in.
func registerCustomCommand(name string) {
	if _, exists := LookupCommand(name); exists {
		return
	}
	RegisterCommand(Command{
		Name:   name,
		Help:   "custom command template",
		Custom: true,
		Run:    runCustomCommand,
	})
}

func runCustomCommand(cc *CommandContext, args string) (string, error) {
	name := cc.currentCommand
	tmpl, ok := customCommands[name]
	if !ok {
		return "", fmt.Errorf("custom command /%s is not loaded", name)
	}
	args = strings.TrimSpace(args)
	if strings.Contains(tmpl, "$ARGUMENTS") && args == "" {
		return "", fmt.Errorf("/%s requires arguments", name)
	}
	expanded := strings.ReplaceAll(tmpl, "$ARGUMENTS", args)
	res := cc.Controller.runPromptLocked(expanded, expanded, InputFromKeyboard)
	return res.Output, res.Err
}

// loadCustomCommands scans personal then repo-local command dirs; repo-local
// wins on name collision (loaded second, overwrites).
func loadCustomCommands(root string) {
	dirs := []string{}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".agent", "commands"))
	}
	dirs = append(dirs, filepath.Join(root, ".agent", "commands"))
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".md")
			if isBuiltinCommand(name) {
				core.EmitStatus(fmt.Sprintf("(custom command /%s ignored — shadows a built-in)", name))
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil || strings.TrimSpace(string(data)) == "" {
				continue
			}
			customCommands[name] = strings.TrimSpace(string(data))
			registerCustomCommand(name)
		}
	}
	if len(customCommands) > 0 {
		var names []string
		for n := range customCommands {
			names = append(names, "/"+n)
		}
		sort.Strings(names)
		core.EmitStatus("custom commands: " + strings.Join(names, " "))
	}
}

func isBuiltinCommand(name string) bool {
	cmd, ok := LookupCommand(name)
	return ok && !cmd.Custom
}

// expandCustomCommand resolves "/name args" into the template with
// $ARGUMENTS substituted. Returns ("", false) when it's not a custom command.
func expandCustomCommand(input string) (string, bool) {
	if !strings.HasPrefix(input, "/") {
		return "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(input, "/"), " ")
	tmpl, ok := customCommands[name]
	if !ok {
		return "", false
	}
	args = strings.TrimSpace(args)
	if strings.Contains(tmpl, "$ARGUMENTS") && args == "" {
		return "", false // template wants arguments; let the caller complain
	}
	return strings.ReplaceAll(tmpl, "$ARGUMENTS", args), true
}
