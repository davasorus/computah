package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandRegistryDrivesHelpAndCompletion(t *testing.T) {
	for _, name := range []string{"help", "commit", "rewind", "resume", "compact", "tools"} {
		if _, ok := LookupCommand(name); !ok {
			t.Fatalf("/%s missing from the shared registry", name)
		}
	}
	names := CommandNames(CapNone)
	joined := strings.Join(names, " ")
	for _, want := range []string{"/help", "/commit", "/rewind", "/resume"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("completion names missing %s: %q", want, joined)
		}
	}
	if strings.Contains(joined, "/reload") {
		t.Fatal("terminal-only /reload must not be offered to non-terminal frontends")
	}
	if !strings.Contains(HelpText(), "/commit") || !strings.Contains(HelpText(), "/rewind") {
		t.Fatalf("help does not come from the registry: %q", HelpText())
	}
	for _, name := range CommandNames(CapTerminal) {
		cmd, _ := LookupCommand(strings.TrimPrefix(name, "/"))
		if cmd.Help == "" {
			t.Fatalf("%s has no help text", name)
		}
	}
}

func TestDispatchCommandUnknown(t *testing.T) {
	ctrl := NewSessionController("http://unused", "m", &Sandbox{Root: t.TempDir()}, &SessionStore{}, nil)
	out, handled, err := DispatchCommand(context.Background(), ctrl, DeclinedInteractor{}, "/not-a-command")
	if handled || out != "" || err != nil {
		t.Fatalf("unknown command: handled=%v out=%q err=%v", handled, out, err)
	}
}

func TestRegistryDispatchesToCustomTemplate(t *testing.T) {
	savedCmds := customCommands
	savedReg := snapshotCommands()
	t.Cleanup(func() { customCommands = savedCmds; restoreCommands(savedReg) })
	customCommands = map[string]string{}
	RegisterCommand(Command{
		Name:   "hello-registry",
		Help:   "custom command template",
		Custom: true,
		Run: func(cc *CommandContext, args string) (string, error) {
			return "hello " + args, nil
		},
	})
	ctrl := NewSessionController("http://unused", "m", &Sandbox{Root: t.TempDir()}, &SessionStore{}, nil)
	out, handled, err := DispatchCommand(context.Background(), ctrl, DeclinedInteractor{}, "/hello-registry world")
	if !handled || err != nil || out != "hello world" {
		t.Fatalf("custom dispatch: handled=%v out=%q err=%v", handled, out, err)
	}
}

func TestCustomCommandsDoNotShadowBuiltins(t *testing.T) {
	if !isBuiltinCommand("commit") {
		t.Fatal("commit must be built in")
	}
	if !isBuiltinCommand("help") {
		t.Fatal("help must be built in")
	}
}

func TestCommandCapabilityBlocksTerminalOnly(t *testing.T) {
	ctrl := NewSessionController("http://unused", "m", &Sandbox{Root: t.TempDir()}, &SessionStore{}, nil)
	res := ctrl.RunCommandCapability(DeclinedInteractor{}, "/reload", CapNone)
	if !res.Handled || res.Err == nil {
		t.Fatalf("non-terminal frontend must reject /reload: %+v", res)
	}
	if ctrl.HandleCommandRequest("reload", CapNone) {
		t.Fatal("CapNone must not satisfy a terminal command")
	}
	if !ctrl.HandleCommandRequest("commit", CapNone) {
		t.Fatal("CapNone must allow /commit")
	}
}

func TestRegistryModelCommandUsesController(t *testing.T) {
	inter := &StatusInteractor{Answers: []string{"2"}}
	ctrl := NewSessionController("http://unused", "m", &Sandbox{Root: t.TempDir()}, &SessionStore{}, nil)
	res := ctrl.RunCommandCapability(inter, "/model chosen-model", CapNone)
	if !res.Handled || res.Err != nil {
		t.Fatalf("model command: %+v", res)
	}
	if got := ctrl.Model(); got != "chosen-model" {
		t.Fatalf("model = %q", got)
	}
	res = ctrl.RunCommandCapability(inter, "/model", CapNone)
	if !strings.Contains(res.Output, "chosen-model") {
		t.Fatalf("model report = %q", res.Output)
	}
}

func TestRewindUsesSuppliedInteractor(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)
	writeCheckpointRestoreTestFile(t, dir, "f.go", "checkpoint state\n")
	takeCheckpoint(dir, "restore me")
	writeCheckpointRestoreTestFile(t, dir, "f.go", "changed\n")

	inter := &StatusInteractor{Answers: []string{"1", "y"}}
	rewindFromCheckpointsWith(inter, dir, checkpoints)
	if got := readCheckpointRestoreTestFile(t, dir, "f.go"); got != "checkpoint state\n" {
		t.Fatalf("interactor-driven rewind did not restore: %q", got)
	}
	if len(inter.Asked) != 2 || !strings.Contains(inter.Asked[0], "rewind to which") ||
		!strings.Contains(inter.Asked[1], "restore tracked files") {
		t.Fatalf("expected choose then confirm, got %q", inter.Asked)
	}
}

func TestRewindCancelThroughInteractor(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)
	writeCheckpointRestoreTestFile(t, dir, "f.go", "checkpoint state\n")
	takeCheckpoint(dir, "restore me")
	writeCheckpointRestoreTestFile(t, dir, "f.go", "changed\n")

	inter := &StatusInteractor{Answers: []string{""}}
	rewindFromCheckpointsWith(inter, dir, checkpoints)
	if got := readCheckpointRestoreTestFile(t, dir, "f.go"); got != "changed\n" {
		t.Fatalf("cancelled rewind changed the tree: %q", got)
	}
}

func TestCommitUsesSuppliedInteractor(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)
	writeCheckpointRestoreTestFile(t, dir, "f.go", "package p\n\nconst x = 1\n")
	if out, err := gitRun(dir, "add", "-A"); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if out, err := gitRun(dir, "commit", "-qm", "chore: base"); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	writeCheckpointRestoreTestFile(t, dir, "f.go", "package p\n\nconst x = 2\n")

	srv := scriptedModelServer(t, []string{"chore: update constant"})
	preserveRuntime(t)
	setRuntimeConnection(srv.URL, "test-model")
	setRuntimeModelConfig("", "", "")

	inter := &StatusInteractor{Answers: []string{"y"}}
	commitAndResetCheckpointsWith(inter, dir, []string{filepath.Join(dir, "f.go")}, func() {})
	if len(inter.Asked) == 0 || !strings.Contains(inter.Asked[0], "commit staged changes") {
		t.Fatalf("commit did not ask through the interactor: %q", inter.Asked)
	}
	log, err := gitRead(dir, "log", "-1", "--pretty=%s")
	if err != nil || !strings.Contains(log, "chore: update constant") {
		t.Fatalf("commit did not run: log=%q err=%v", log, err)
	}
}

func TestResumeUsesSuppliedInteractor(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := t.TempDir()
	st := newSessionStore(root)
	t.Cleanup(st.Close)
	st.Append([]Message{{Role: "system", Content: "s"}, {Role: "user", Content: "first"}})
	if !st.HasTranscript() {
		t.Fatal("fixture session was not written")
	}

	ctrl := NewSessionController("http://unused", "m", &Sandbox{Root: root}, st, []Message{{Role: "system", Content: "s"}})
	inter := &StatusInteractor{Answers: []string{"1"}}
	res := ctrl.RunCommandWith(inter, "/resume")
	if res.Err != nil {
		t.Fatalf("resume: %v", res.Err)
	}
	found := false
	for _, m := range ctrl.Snapshot() {
		if m.Content == "first" {
			found = true
		}
	}
	if !found {
		t.Fatalf("resume did not pull the saved message: %+v", ctrl.Snapshot())
	}
}

func TestHelpHasNoDuplicateLegacyCommandList(t *testing.T) {
	h := HelpText()
	if strings.Index(h, "/agents") > strings.Index(h, "/help") {
		t.Fatalf("help is not registry-generated: %q", h)
	}
	if strings.Contains(h, "/models /effort") {
		t.Fatalf("legacy hardcoded help still present: %q", h)
	}
}

func TestCustomCommandLoadRegistersInRegistry(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := t.TempDir()
	dir := filepath.Join(root, ".agent", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "standup.md"), []byte("Summarize the log."), 0o644); err != nil {
		t.Fatal(err)
	}
	savedCmds := customCommands
	savedReg := snapshotCommands()
	t.Cleanup(func() { customCommands = savedCmds; restoreCommands(savedReg) })
	customCommands = map[string]string{}
	loadCustomCommands(root)
	if _, ok := LookupCommand("standup"); !ok {
		t.Fatal("loaded custom command missing from the registry")
	}
	found := false
	for _, name := range completionCandidates("/sta", true) {
		if name == "/standup" {
			found = true
		}
	}
	if !found {
		t.Fatal("custom command missing from completion")
	}
}

func TestLegacyInfoCommandStillWorks(t *testing.T) {
	out, handled := RunInfoCommand("/help", "http://x", "m", nil, &SessionStore{})
	if !handled || !strings.Contains(out, "/commit") {
		t.Fatalf("legacy info dispatch: handled=%v out=%q", handled, out)
	}
}

func TestTerminalOnlyCapabilityIsDeclared(t *testing.T) {
	cmd, ok := LookupCommand("reload")
	if !ok || cmd.Needs != CapTerminal {
		t.Fatalf("/reload capability = %+v, %v", cmd, ok)
	}
}
