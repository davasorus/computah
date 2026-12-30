package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/config"
)

func resetCommandFlags(cmd *cobra.Command) {
	reset := func(f *pflag.Flag) {
		if slice, ok := f.Value.(pflag.SliceValue); ok {
			_ = slice.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	cmd.Flags().VisitAll(reset)
	cmd.PersistentFlags().VisitAll(reset)
	for _, sub := range cmd.Commands() {
		resetCommandFlags(sub)
	}
}

func runCmdForTest(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	// Command flags are process-global and Cobra retains values between
	// executions. Reset package-bound values so each test starts fresh.
	mcpCommand, mcpArgs, mcpURL = "", nil, ""
	mcpAuth, mcpToken, mcpTokenEnvName = "", "", ""
	mcpPrefer, mcpHint, mcpNoPfx, mcpReplace = false, "", false, false
	configInitForce = false
	sessionsJSON, sessionsYes = false, false
	doctorJSON = false
	execYes, execQuiet, execOutput, execResume, execTurns = false, false, "text", "", 0
	resetCommandFlags(rootCmd)
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append([]string{cmd.Name()}, args...))
	rootCmd.SilenceUsage = true
	rootCmd.SilenceErrors = true
	err := rootCmd.Execute()
	return out.String(), err
}

func setCmdHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("COMPUTAH_API_KEY", "")
	t.Setenv("COMPUTAH_URL", "")
	t.Setenv("COMPUTAH_MODEL", "")
	return home
}

func TestConfigCommandSetGetUnsetValidate(t *testing.T) {
	home := setCmdHome(t)
	out, err := runCmdForTest(t, configCmd, "set", "model", "4711")
	if err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}
	out, err = runCmdForTest(t, configCmd, "set", "max_tokens", "16384")
	if err != nil {
		t.Fatalf("set max_tokens: %v\n%s", err, out)
	}
	out, err = runCmdForTest(t, configCmd, "get", "model")
	if err != nil || strings.TrimSpace(out) != `"4711"` {
		t.Fatalf("get model = %q, %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(home, ".agent", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["model"] != "4711" || raw["max_tokens"] != float64(16384) {
		t.Fatalf("config JSON = %v", raw)
	}
	out, err = runCmdForTest(t, configCmd, "validate")
	if err != nil || !strings.Contains(out, "valid") {
		t.Fatalf("validate = %q, %v", out, err)
	}
	out, err = runCmdForTest(t, configCmd, "unset", "model")
	if err != nil {
		t.Fatalf("unset: %v\n%s", err, out)
	}
	out, err = runCmdForTest(t, configCmd, "get", "model")
	if err == nil || !strings.Contains(err.Error(), "unset") {
		t.Fatalf("get after unset = %q, %v", out, err)
	}
}

func TestConfigSetRejectsNegativeAndMissingKeys(t *testing.T) {
	setCmdHome(t)
	out, err := runCmdForTest(t, configCmd, "set", "max_tokens", "-5")
	if err == nil || !strings.Contains(err.Error(), "at least 0") {
		t.Fatalf("negative error = %v, %s", err, out)
	}
	out, err = runCmdForTest(t, configCmd, "set", "does_not_exist", "x")
	if err == nil || !strings.Contains(err.Error(), "unknown config key") {
		t.Fatalf("unknown key error = %v, %s", err, out)
	}
}

func TestConfigInitForceBacksUpExistingConfig(t *testing.T) {
	home := setCmdHome(t)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte("{\"api_key\":\"secret\",\"// note\":\"keep\"}\n")
	if err := os.WriteFile(p, original, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCmdForTest(t, configCmd, "init", "--force")
	if err != nil {
		t.Fatalf("init --force: %v\n%s", err, out)
	}
	backup, err := os.ReadFile(p + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != string(original) {
		t.Fatalf("backup = %q, want %q", backup, original)
	}
}

func TestConfigAddMCPAuthModes(t *testing.T) {
	home := setCmdHome(t)
	out, err := runCmdForTest(t, configCmd, "add-mcp", "anon", "--url", "http://localhost:8088/mcp/", "--auth", "none")
	if err != nil {
		t.Fatalf("add-mcp none: %v\n%s", err, out)
	}
	cfg := readCmdConfig(t, home)
	if got := cfg.MCPServers["anon"].EffectiveAuthMode(); got != "none" {
		t.Fatalf("anon auth = %q", got)
	}

	t.Setenv("MCP_TEST_TOKEN", "secret")
	out, err = runCmdForTest(t, configCmd, "add-mcp", "keyed", "--url", "https://example.test/mcp", "--auth", "api_key", "--token-env", "MCP_TEST_TOKEN")
	if err != nil {
		t.Fatalf("add-mcp api_key: %v\n%s", err, out)
	}
	cfg = readCmdConfig(t, home)
	if got := cfg.MCPServers["keyed"].EffectiveAuthMode(); got != "api_key" {
		t.Fatalf("keyed auth = %q", got)
	}

	out, err = runCmdForTest(t, configCmd, "add-mcp", "oauth", "--url", "https://example.test/mcp", "--auth", "oauth")
	if err != nil {
		t.Fatalf("add-mcp oauth: %v\n%s", err, out)
	}
	cfg = readCmdConfig(t, home)
	if got := cfg.MCPServers["oauth"].EffectiveAuthMode(); got != "oauth" {
		t.Fatalf("oauth auth = %q", got)
	}

	out, err = runCmdForTest(t, configCmd, "add-mcp", "bad", "--url", "https://example.test/mcp", "--auth", "basic")
	if err == nil {
		t.Fatalf("invalid auth mode should fail: %s", out)
	}
}

func TestConfigAddMCPNoAuthDoesNotInheritToken(t *testing.T) {
	home := setCmdHome(t)
	writeCmdConfig(t, home, `{"mcp_servers":{"srv":{"url":"https://example.test/mcp","token":"old"}}}`)
	out, err := runCmdForTest(t, configCmd, "add-mcp", "srv", "--url", "https://example.test/mcp", "--auth", "none")
	if err != nil {
		t.Fatalf("add-mcp auth none: %v\n%s", err, out)
	}
	srv := readCmdConfig(t, home).MCPServers["srv"]
	if srv.Auth != "none" || srv.Token != "" || srv.TokenEnv != "" {
		t.Fatalf("auth none inherited credentials: %+v", srv)
	}
}

func TestConfigAddMCPMergesExistingFields(t *testing.T) {
	home := setCmdHome(t)
	writeCmdConfig(t, home, `{"mcp_servers":{"srv":{"command":"old","env":{"A":"B"},"headers":{"X":"Y"},"read_only":true,"read_only_tools":["search"],"token":"secret"}}}`)

	out, err := runCmdForTest(t, configCmd, "add-mcp", "srv", "--command", "new", "--arg", "serve")
	if err != nil {
		t.Fatalf("add-mcp: %v\n%s", err, out)
	}
	cfg := readCmdConfig(t, home)
	srv := cfg.MCPServers["srv"]
	if srv.Command != "new" || len(srv.Args) != 1 || srv.Args[0] != "serve" {
		t.Fatalf("server = %+v", srv)
	}
	if srv.Env["A"] != "B" || srv.Headers["X"] != "Y" || !srv.ReadOnly || srv.ReadOnlyTools[0] != "search" || srv.Token != "secret" {
		t.Fatalf("merge lost fields: %+v", srv)
	}
}

func TestConfigAddMCPReplaceDropsOldFields(t *testing.T) {
	home := setCmdHome(t)
	writeCmdConfig(t, home, `{"mcp_servers":{"srv":{"command":"old","env":{"A":"B"},"read_only":true}}}`)

	out, err := runCmdForTest(t, configCmd, "add-mcp", "srv", "--url", "https://example.test", "--replace")
	if err != nil {
		t.Fatalf("add-mcp --replace: %v\n%s", err, out)
	}
	srv := readCmdConfig(t, home).MCPServers["srv"]
	if srv.URL == "" || srv.Command != "" || srv.Env != nil || srv.ReadOnly {
		t.Fatalf("replace retained old fields: %+v", srv)
	}
}

func TestConfigSetHookAndRemove(t *testing.T) {
	home := setCmdHome(t)
	out, err := runCmdForTest(t, configCmd, "set-hook", "post_turn", "echo done")
	if err != nil {
		t.Fatalf("set-hook: %v\n%s", err, out)
	}
	if got := readCmdConfig(t, home).Hooks["post_turn"]; got != "echo done" {
		t.Fatalf("hook = %q", got)
	}
	out, err = runCmdForTest(t, configCmd, "remove-hook", "post_turn")
	if err != nil {
		t.Fatalf("remove-hook: %v\n%s", err, out)
	}
	if _, ok := readCmdConfig(t, home).Hooks["post_turn"]; ok {
		t.Fatal("hook was not removed")
	}
}

func TestConfigEditUsesEditorAndValidates(t *testing.T) {
	home := setCmdHome(t)
	t.Setenv("VISUAL", "")
	// EDITOR is a shell command. "true" returns without modifying the file,
	// which is enough to exercise the edit and validation path.
	t.Setenv("EDITOR", "true")
	out, err := runCmdForTest(t, configCmd, "edit")
	if err != nil {
		t.Fatalf("edit: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".agent", "config.json")); err != nil {
		t.Fatalf("edit did not create config: %v", err)
	}
	t.Setenv("EDITOR", "")
	if _, err := runCmdForTest(t, configCmd, "edit"); err == nil {
		t.Fatal("edit without EDITOR must fail")
	}
}

func TestDoctorFindsModelAndTools(t *testing.T) {
	home := setCmdHome(t)
	srv := stubModelServer(t)
	writeCmdConfig(t, home, `{"url":"`+srv.URL+`","model":"test-model"}`)
	out, err := runCmdForTest(t, doctorCmd, t.TempDir())
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, want := range []string{"config", "model server", "git", "shell", "git repo"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output lacks %q: %s", want, out)
		}
	}
}

func TestDoctorJSONReportsUnavailableServer(t *testing.T) {
	setCmdHome(t)
	out, err := runCmdForTest(t, doctorCmd, "--json", t.TempDir())
	if err == nil {
		t.Fatalf("doctor must fail when model server is absent: %s", out)
	}
	var checks []doctorCheck
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &checks); err != nil {
		t.Fatalf("invalid doctor JSON %q: %v", out, err)
	}
	var found bool
	for _, check := range checks {
		if check.Name == "model server" {
			found = true
			if check.OK {
				t.Fatal("unreachable model server marked OK")
			}
		}
	}
	if !found {
		t.Fatal("model server check missing")
	}
}

func TestSessionsCommandsListShowRemove(t *testing.T) {
	setCmdHome(t)
	root := t.TempDir()
	st := newSessionForCmdTest(t, root, "remember this")
	name := strings.TrimSuffix(filepath.Base(st.Path()), ".jsonl")
	st.Close()

	out, err := runCmdForTest(t, sessionsCmd, "list", "--json", root)
	if err != nil {
		t.Fatalf("sessions list: %v\n%s", err, out)
	}
	var sessions []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &sessions); err != nil {
		t.Fatalf("invalid sessions JSON %q: %v", out, err)
	}
	if len(sessions) != 1 || sessions[0].Name != name {
		t.Fatalf("sessions = %+v", sessions)
	}
	out, err = runCmdForTest(t, sessionsCmd, "show", name, root)
	if err != nil || !strings.Contains(out, "remember this") {
		t.Fatalf("sessions show = %q, %v", out, err)
	}
	out, err = runCmdForTest(t, sessionsCmd, "rm", name, root)
	if err == nil || !strings.Contains(err.Error(), "without --yes") {
		t.Fatalf("rm without --yes = %q, %v", out, err)
	}
	out, err = runCmdForTest(t, sessionsCmd, "rm", "--yes", name, root)
	if err != nil {
		t.Fatalf("sessions rm: %v\n%s", err, out)
	}
	if _, err := os.Stat(st.Path()); !os.IsNotExist(err) {
		t.Fatalf("session remains after rm: %v", err)
	}
}

func TestVersionCommandWritesToCommandOutput(t *testing.T) {
	old := version
	version = "test-version"
	t.Cleanup(func() { version = old })
	out, err := runCmdForTest(t, versionCmd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "test-version") {
		t.Fatalf("version output = %q", out)
	}
}

func writeCmdConfig(t *testing.T, home, text string) {
	t.Helper()
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readCmdConfig(t *testing.T, home string) config.Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".agent", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func stubModelServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newSessionForCmdTest(t *testing.T, root, prompt string) *agent.SessionStore {
	t.Helper()
	st := agent.NewSessionStore(root)
	t.Cleanup(st.Close)
	st.Append([]agent.Message{{Role: "system", Content: "sys"}, {Role: "user", Content: prompt}})
	return st
}
