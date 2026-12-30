package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/config"
)

func writeOAuthCredentialForTest(t *testing.T, home, name, serverURL string, token map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".agent", "mcp-oauth")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(name))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
	cred := map[string]any{
		"version":        1,
		"server_url":     serverURL,
		"client_id":      "client",
		"token_endpoint": serverURL + "/token",
		"token":          token,
	}
	data, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMCPStatusAndLogout(t *testing.T) {
	home := setCmdHome(t)
	const serverURL = "https://example.test/mcp"
	writeCmdConfig(t, home, `{"mcp_servers":{"remote":{"url":"`+serverURL+`"}}}`)
	writeOAuthCredentialForTest(t, home, "remote", serverURL, map[string]any{
		"access_token":  "secret-access",
		"refresh_token": "secret-refresh",
		"expiry":        time.Now().Add(time.Hour).Format(time.RFC3339),
	})

	out, err := runCmdForTest(t, mcpCmd, "status")
	if err != nil {
		t.Fatalf("mcp status: %v\n%s", err, out)
	}
	if !strings.Contains(out, "remote") || !strings.Contains(out, "OAuth signed in") {
		t.Fatalf("status output = %q", out)
	}
	if strings.Contains(out, "secret-access") || strings.Contains(out, "secret-refresh") {
		t.Fatalf("status exposes token material: %s", out)
	}

	out, err = runCmdForTest(t, mcpCmd, "logout", "remote")
	if err != nil {
		t.Fatalf("mcp logout: %v\n%s", err, out)
	}
	if status := agent.MCPOAuthStatusFor("remote", config.MCPServerConfig{URL: serverURL}); !status.NeedsLogin {
		t.Fatalf("credential survived logout: %#v", status)
	}
}

func TestConfigRemoveMCPDeletesOAuthCredentials(t *testing.T) {
	home := setCmdHome(t)
	const serverURL = "https://example.test/mcp"
	writeCmdConfig(t, home, `{"mcp_servers":{"remote":{"url":"`+serverURL+`"}}}`)
	writeOAuthCredentialForTest(t, home, "remote", serverURL, map[string]any{
		"access_token": "secret-access",
	})

	out, err := runCmdForTest(t, configCmd, "remove-mcp", "remote")
	if err != nil {
		t.Fatalf("remove-mcp: %v\n%s", err, out)
	}
	if !strings.Contains(out, "removed saved OAuth credentials") {
		t.Fatalf("remove-mcp output = %q", out)
	}
	if status := agent.MCPOAuthStatusFor("remote", config.MCPServerConfig{URL: serverURL}); !status.NeedsLogin {
		t.Fatalf("credential survived remove-mcp: %#v", status)
	}
}

func TestDoctorReportsMCPOAuthStatus(t *testing.T) {
	home := setCmdHome(t)
	writeCmdConfig(t, home, `{"url":"http://127.0.0.1:1","mcp_servers":{"remote":{"url":"https://example.test/mcp"}}}`)
	out, _ := runCmdForTest(t, doctorCmd, "--json", t.TempDir())
	var checks []doctorCheck
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &checks); err != nil {
		t.Fatalf("invalid doctor JSON %q: %v", out, err)
	}
	for _, check := range checks {
		if check.Name == "mcp: remote" {
			if check.OK || !strings.Contains(check.Detail, "mcp login remote") {
				t.Fatalf("doctor MCP check = %#v", check)
			}
			return
		}
	}
	t.Fatalf("doctor output lacks MCP OAuth status: %s", out)
}
