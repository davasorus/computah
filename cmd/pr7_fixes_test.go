package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/agent"
)

func TestRunWorkdirFailsBeforeModelDiscovery(t *testing.T) {
	setCmdHome(t)
	missing := filepath.Join(t.TempDir(), "missing")
	code := agent.Run(agent.Options{
		URL:            "http://127.0.0.1:1",
		PositionalRoot: missing,
		Prompt:         "hello",
		ExecQuiet:      true,
		Output:         &strings.Builder{},
		ErrorOutput:    &strings.Builder{},
	})
	if code == 0 {
		t.Fatal("nonexistent workdir returned success")
	}
}

func TestSessionCommandsResolveRelativeWorkdir(t *testing.T) {
	home := setCmdHome(t)
	root := t.TempDir()
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldwd) })

	st := agent.NewSessionStore(root)
	st.Append([]agent.Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "relative path"}})
	name := strings.TrimSuffix(filepath.Base(st.Path()), ".jsonl")
	st.Close()

	out, err := runCmdForTest(t, sessionsCmd, "list", ".")
	if err != nil {
		t.Fatalf("sessions list .: %v\n%s", err, out)
	}
	if !strings.Contains(out, name) {
		t.Fatalf("relative workdir did not find session %q: %s", name, out)
	}

	out, err = runCmdForTest(t, sessionsCmd, "show", name, ".")
	if err != nil || !strings.Contains(out, "relative path") {
		t.Fatalf("sessions show . = %q, %v", out, err)
	}
	_ = home
}

func TestBareCommandAcceptsResumeAndWorkdir(t *testing.T) {
	setCmdHome(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldwd) })

	// The command must reach workdir validation instead of failing in Cobra
	// with "unknown flag" or "unknown command".
	_, err = runCmdForTest(t, rootCmd, "--resume", "latest", ".")
	if err != nil && (strings.Contains(err.Error(), "unknown command") || strings.Contains(err.Error(), "unknown flag")) {
		t.Fatalf("bare root did not accept run syntax: %v", err)
	}
}
