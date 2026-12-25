package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAutoApprovedReadsStayInsideWorkspace(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRoot := curRoot
	curRoot = root
	t.Cleanup(func() { curRoot = oldRoot })
	cases := []struct {
		cmd  string
		want bool
	}{
		{"cat inside.txt", true},
		{"cat ../outside/secret.txt", false},
		{"cat /etc/passwd", false},
		{"cat /c/Users/secret.txt", false},
		{"cat " + filepath.Join(outside, "secret.txt"), false},
		{"cat .env", false},
		{"grep needle ./inside.txt", true},
		{"grep needle ../../outside/secret.txt", false},
		{"grep -n String inside.txt", true},
		{"grep -n String ../outside/secret.txt", false},
		{"file inside.txt", true},
		{"tree inside.txt", true},
		{"ls -la", true},
		{"cat " + strings.ReplaceAll(filepath.Join(outside, "secret.txt"), string(filepath.Separator), "/"), false},
	}
	for _, tc := range cases {
		if got := autoApprovedIn(tc.cmd, root); got != tc.want {
			t.Errorf("autoApprovedIn(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestExactAllowRuleDoesNotNormalizeNewlineAliases(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	first := "echo harmless"
	second := "echo harmless #\necho pwned"
	if msg := appendExactAllow(first, root); msg != "" {
		t.Fatalf("append exact: %s", msg)
	}
	if autoApprovedIn(second, root) {
		t.Fatal("a newline alias must not match an exact allow rule")
	}
	if msg := appendExactAllow(second, root); !strings.Contains(msg, "multi-line") {
		t.Fatalf("multi-line exact rule must be rejected, got %q", msg)
	}
}

func TestCommandToolsHonorPreCommandHook(t *testing.T) {
	setTestHome(t, t.TempDir())
	setHelperProcessEnv(t)
	isolateToolRegistry(t)
	root := t.TempDir()
	marker := filepath.Join(root, "ran")
	writeManifest(t, filepath.Join(root, ".agent", "tools"), "touch.json", cmdToolManifest{
		Name:    "touch_marker",
		Command: helperProcessArgs("touch", marker),
	})
	trustRepoTools(t, root)
	commandToolAutoApproveNames = []string{"touch_marker"}
	loadCommandTools(root)

	oldHooks := hooks
	hooks = map[string]string{"pre_command": "exit 1"}
	t.Cleanup(func() { hooks = oldHooks })

	sb := &Sandbox{Root: root}
	out := sb.Execute("touch_marker", nil)
	if !strings.Contains(out, "pre_command") {
		t.Fatalf("pre_command must block command tools, got %q", out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("blocked command tool executed: %v", err)
	}
}

func TestMCPToolApprovalCarriesArgumentsAndCapability(t *testing.T) {
	s := &mcpServer{name: "srv", owner: "test"}
	var gotPrompt string
	var gotAllowAlways bool
	oldMode, oldHandler := approvals.mode, approvals.tuiHandler
	approvals.mode = approvalTUI
	approvals.tuiHandler = func(id, prompt, tool string, allowAlways bool) approvalDecision {
		gotPrompt = prompt
		gotAllowAlways = allowAlways
		return approveDeny
	}
	t.Cleanup(func() {
		approvals.mu.Lock()
		approvals.mode, approvals.tuiHandler = oldMode, oldHandler
		approvals.mu.Unlock()
	})
	startRuntimeForApprovalTest(t)

	s.publishTools([]*mcp.Tool{{Name: "delete", Description: "delete a record"}})
	tool, ok := toolByName["srv_delete"]
	if !ok {
		t.Fatal("MCP tool was not registered")
	}
	tool.Handler(&Sandbox{Root: t.TempDir()}, toolArgs{"id": "42"})
	if gotPrompt == "" || !strings.Contains(gotPrompt, `"id":"42"`) {
		t.Fatalf("MCP approval must include arguments: %q", gotPrompt)
	}
	if gotAllowAlways {
		t.Fatal("MCP approval must not offer a durable allow rule")
	}
}

func TestTrustFingerprintIncludesReferencedScripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts require a POSIX shell")
	}
	setTestHome(t, t.TempDir())
	isolateToolRegistry(t)
	root := t.TempDir()
	dir := filepath.Join(root, ".agent", "tools")
	script := filepath.Join(root, "scripts", "deploy.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("echo safe\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := cmdToolManifest{Name: "deploy_script", Command: []string{script}}
	writeManifest(t, dir, "deploy.json", manifest)
	if _, err := TrustCommandTools(root); err != nil {
		t.Fatal(err)
	}
	if !commandToolsTrusted(root) {
		t.Fatal("trusted script manifest must load")
	}
	if err := os.WriteFile(script, []byte("echo changed\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if commandToolsTrusted(root) {
		t.Fatal("changing a referenced script must invalidate trust")
	}
}

func TestConfigRedactsAPIKey(t *testing.T) {
	cfg := Config{APIKey: "sk-secret-value", Model: "model"}
	data, err := json.Marshal(redactedConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sk-secret-value") {
		t.Fatalf("config output leaked API key: %s", data)
	}
}

func TestMCPBearerTokenUsesEnvironment(t *testing.T) {
	t.Setenv("COMPUTAH_TEST_MCP_TOKEN", "from-env")
	got, err := MCPBearerToken(MCPServerConfig{Token: "literal", TokenEnv: "COMPUTAH_TEST_MCP_TOKEN"})
	if err != nil || got != "from-env" {
		t.Fatalf("token = %q, err = %v", got, err)
	}
	if _, err := MCPBearerToken(MCPServerConfig{TokenEnv: "COMPUTAH_TEST_MISSING_TOKEN"}); err == nil {
		t.Fatal("missing token environment variable must fail closed")
	}
}

func TestCommandEnvironmentRemovesComputahSecrets(t *testing.T) {
	t.Setenv("COMPUTAH_API_KEY", "api-secret")
	t.Setenv("COMPUTAH_DASH_TOKEN", "dash-secret")
	t.Setenv("COMPUTAH_SAFE_SETTING", "keep")
	env := strings.Join(commandEnvironment(), "\n")
	if strings.Contains(env, "COMPUTAH_API_KEY=") || strings.Contains(env, "COMPUTAH_DASH_TOKEN=") {
		t.Fatalf("child environment contains a Computah secret: %s", env)
	}
	if !strings.Contains(env, "COMPUTAH_SAFE_SETTING=keep") {
		t.Fatal("unrelated environment must be preserved")
	}
}

func TestHistoryFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not meaningful on Windows")
	}
	home := t.TempDir()
	setTestHome(t, home)
	h := newFileHistory()
	h.Add("secret command")
	info, err := os.Stat(filepath.Join(home, ".agent", "history"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("history mode = %o, want 600", mode)
	}
}

func TestAgentsMDStopsAtWorkingDirectory(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "AGENTS.md"), []byte("PARENT-MARKER"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadAgentsMD(child); strings.Contains(got, "PARENT-MARKER") {
		t.Fatalf("AGENTS.md escaped the working directory: %q", got)
	}
}
