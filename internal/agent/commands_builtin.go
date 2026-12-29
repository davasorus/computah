// Built-in slash commands. Every entry registers in the shared registry so
// help, completion, and dispatch all use one table. Commands ask questions
// through CommandContext.Interactor; none reads terminal input directly.
package agent

import (
	"fmt"
	"strings"
)

func init() {
	RegisterCommand(Command{Name: "help", Help: "list commands and input shortcuts", Run: cmdHelp})
	RegisterCommand(Command{Name: "tools", Help: "list available tools", Run: cmdTools})
	RegisterCommand(Command{Name: "stats", Help: "show request and token statistics", Run: cmdStats})
	RegisterCommand(Command{Name: "budget", Help: "show the session token budget", Run: cmdBudget})
	RegisterCommand(Command{Name: "context", Help: "show context size", Run: cmdContext})
	RegisterCommand(Command{Name: "models", Help: "list server models", Run: cmdModels})
	RegisterCommand(Command{Name: "tree", Help: "show the session tree", Run: cmdTree})
	RegisterCommand(Command{Name: "sessions", Help: "list saved sessions", Run: cmdSessions})
	RegisterCommand(Command{Name: "todos", Help: "show the working todo list", Run: cmdTodos})
	RegisterCommand(Command{Name: "agents", Help: "list configured agent roles", Run: cmdAgents})
	RegisterCommand(Command{Name: "effort", Usage: "[low|medium|high|off]", Help: "show or set reasoning effort", Run: cmdEffort})
	RegisterCommand(Command{Name: "verify", Help: "run the configured verify command", Run: cmdVerify})
	RegisterCommand(Command{Name: "model", Usage: "[id]", Help: "show or change the active model", Run: cmdModel})
	RegisterCommand(Command{Name: "compact", Help: "distill the session into a fresh context", Run: cmdCompact})
	RegisterCommand(Command{Name: "plan", Usage: "<task>", Help: "explore read-only and propose a plan", Run: cmdPlan})
	RegisterCommand(Command{Name: "init", Help: "generate AGENTS.md for this repository", Run: cmdInit})
	RegisterCommand(Command{Name: "copy", Help: "copy the last assistant reply", Run: cmdCopy})
	RegisterCommand(Command{Name: "ctx", Usage: "[v1|v2]", Help: "show or set the context mode", Run: cmdCtx})
	RegisterCommand(Command{Name: "resume", Usage: "[name]", Help: "pull a saved session into this one", Run: cmdResume})
	RegisterCommand(Command{Name: "fork", Help: "fork this session into a new file", Run: cmdFork})
	RegisterCommand(Command{Name: "commit", Help: "generate a message and commit changes", Run: cmdCommit})
	RegisterCommand(Command{Name: "rewind", Help: "restore files to a checkpoint", Run: cmdRewind})
	RegisterCommand(Command{Name: "diff", Usage: "[path]", Help: "show changes from the session baseline", Run: cmdDiff})
	RegisterCommand(Command{Name: "undo", Usage: "<path>", Help: "restore a file from the session backup", Run: cmdUndo})
	RegisterCommand(Command{Name: "allow", Usage: "[rule|revoke N]", Help: "show or change auto-approval rules", Run: cmdAllow})
	RegisterCommand(Command{Name: "reload", Needs: CapTerminal, Help: "rebuild and restart computah", Run: cmdReload})
}

func cmdHelp(cc *CommandContext, _ string) (string, error) { return HelpText(), nil }

func cmdTools(cc *CommandContext, _ string) (string, error) {
	var b strings.Builder
	b.WriteString("available tools:\n")
	for _, t := range cc.Controller.Runtime().ToolRegistry().snapshot() {
		fmt.Fprintf(&b, "  %-24s %s\n", t.Name, firstSentence(t.Desc))
	}
	return b.String(), nil
}

func cmdStats(cc *CommandContext, _ string) (string, error) {
	return cc.Controller.Session().statsRender(), nil
}

func cmdBudget(cc *CommandContext, _ string) (string, error) {
	return cc.Controller.Session().renderBudget(), nil
}

func cmdContext(cc *CommandContext, _ string) (string, error) {
	return fmt.Sprintf("context: ~%d tokens of a %d-token budget (%d messages)\n",
		estimateTokens(cc.Controller.Snapshot()), autoCompactTokens, len(cc.Controller.Snapshot())), nil
}

func cmdModels(cc *CommandContext, _ string) (string, error) {
	return renderServerModels(cc.Controller.baseURL, cc.Controller.Model()), nil
}

func cmdTree(cc *CommandContext, _ string) (string, error) {
	return cc.Controller.st.sessionTree(), nil
}

func cmdSessions(cc *CommandContext, _ string) (string, error) {
	return cc.Controller.st.sessions(), nil
}

func cmdTodos(cc *CommandContext, _ string) (string, error) {
	return renderTodoLinesForSession(cc.Controller.Session()), nil
}

func cmdAgents(cc *CommandContext, _ string) (string, error) {
	return renderAgentRoles(), nil
}

func cmdEffort(cc *CommandContext, args string) (string, error) {
	if args == "" {
		return renderEffortForRuntime(cc.Controller.Runtime()), nil
	}
	switch args {
	case "off":
		cc.Controller.Runtime().SetEfforts("", "")
		return "reasoning_effort no longer sent — server default applies", nil
	case "low", "medium", "high":
		_, plan := cc.Controller.Runtime().Efforts()
		cc.Controller.Runtime().SetEfforts(args, plan)
		return "reasoning effort → " + args + " (takes effect next request)", nil
	default:
		return "usage: /effort [low|medium|high|off]", nil
	}
}

// renderEffortForRuntime reports the runtime's reasoning-effort configuration.
func renderEffortForRuntime(rt *Runtime) string {
	normal, plan := rt.Efforts()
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

func cmdVerify(cc *CommandContext, _ string) (string, error) {
	res := cc.Controller.verifyLocked()
	return res.Output, res.Err
}

func cmdModel(cc *CommandContext, args string) (string, error) {
	if args == "" {
		return "current model: " + cc.Controller.Model(), nil
	}
	cc.Controller.SetModel(args)
	return "switched to model: " + args, nil
}

func cmdCompact(cc *CommandContext, _ string) (string, error) {
	messages := CompactForSession(cc.Context, cc.Controller.Runtime(), cc.Controller.Session(), cc.Controller.baseURL, cc.Controller.Runtime().AuxModel(), cc.Controller.Snapshot(), cc.Controller.st)
	cc.Controller.Replace(messages)
	cc.Controller.Persist()
	return "", nil
}

func cmdPlan(cc *CommandContext, args string) (string, error) {
	if args == "" {
		return "usage: /plan <task> — explores read-only, proposes a plan, executes on your approval", nil
	}
	res := cc.Controller.runPlanLocked(args)
	return res.Output, res.Err
}

func cmdInit(cc *CommandContext, _ string) (string, error) {
	res := cc.Controller.runPromptLocked(initPrompt, initPrompt, InputFromKeyboard)
	return res.Output, res.Err
}

func cmdCopy(cc *CommandContext, _ string) (string, error) {
	handleCopy(cc.Controller.Snapshot())
	return "", nil
}

func cmdCtx(cc *CommandContext, args string) (string, error) {
	switch args {
	case "":
		mode := "v1 (full transcript, cache-friendly)"
		if cc.Controller.Runtime().ContextV2() {
			mode = "v2 (distilled per turn, default)"
		}
		return "context mode: " + mode + " — /ctx v1 | /ctx v2", nil
	case "v2":
		cc.Controller.Runtime().SetContextV2(true)
		return "context v2 ON — each turn sends a distilled context; watch /stats TTFB for the reprocess cost", nil
	case "v1":
		cc.Controller.Runtime().SetContextV2(false)
		return "context v1 — full transcript resumes next turn", nil
	default:
		return "usage: /ctx [v1|v2]", nil
	}
}

func cmdResume(cc *CommandContext, args string) (string, error) {
	st := cc.Controller.st
	path := ""
	var err error
	if args == "" {
		path, err = st.pickSessionWith(cc.Interactor)
	} else {
		path, err = st.resolveSession(args)
	}
	if err != nil {
		return "", err
	}
	hist, err := loadSession(path, resumeTail)
	if err != nil {
		return "", err
	}
	cc.Controller.mu.Lock()
	cc.Controller.messages = append(cc.Controller.messages, hist...)
	cc.Controller.mu.Unlock()
	cc.Controller.Persist()
	return fmt.Sprintf("pulled %d messages from %s into this session", len(hist), filepathBase(path)), nil
}

func cmdFork(cc *CommandContext, _ string) (string, error) {
	name, err := cc.Controller.st.Fork(cc.Controller.Snapshot())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("forked — now writing to %s; the original session is frozen (return to it with /resume)", name), nil
}

func cmdCommit(cc *CommandContext, _ string) (string, error) {
	commitAndResetCheckpointsWith(cc.Interactor, cc.Controller.sb.Root, cc.Controller.sb.ModifiedFiles(), cc.Controller.ClearCheckpoints)
	return "", nil
}

func cmdRewind(cc *CommandContext, _ string) (string, error) {
	rewindFromCheckpointsWith(cc.Interactor, cc.Controller.sb.Root, cc.Controller.Checkpoints())
	return "", nil
}

func cmdDiff(cc *CommandContext, args string) (string, error) {
	handleDiff(cc.Controller.sb, args)
	return "", nil
}

func cmdUndo(cc *CommandContext, args string) (string, error) {
	handleUndo(cc.Controller.sb, args)
	return "", nil
}

func cmdAllow(cc *CommandContext, args string) (string, error) {
	handleAllow(args)
	return "", nil
}

func cmdReload(cc *CommandContext, _ string) (string, error) {
	handleReloadWith(cc.Interactor, cc.Controller.baseURL, cc.Controller.Model(), cc.Controller.sb.Root)
	return "", nil
}
