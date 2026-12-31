package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestSaveLoadRoundTrip(t *testing.T) {
	home := testHome(t)
	want := Config{
		URL: "http://localhost:1234/v1", Model: "m", MaxTokens: 16384,
		MaxFixAttempts: 3, ChatRetryAttempts: 4, CapNudgeLimit: 5,
		ResumeTail: 60, SubtaskMaxDepth: 2, ContextV2Budget: 9000,
		ContextV2Window: 20, ShellEnv: "inherit",
	}
	backup, err := Save(want)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if backup != "" {
		t.Fatalf("first Save backup = %q, want empty", backup)
	}
	got, found, err := Load()
	if err != nil || !found {
		t.Fatalf("Load: found=%v err=%v", found, err)
	}
	if got.Model != want.Model || got.MaxTokens != want.MaxTokens ||
		got.MaxFixAttempts != want.MaxFixAttempts || got.ChatRetryAttempts != want.ChatRetryAttempts ||
		got.CapNudgeLimit != want.CapNudgeLimit || got.ResumeTail != want.ResumeTail ||
		got.SubtaskMaxDepth != want.SubtaskMaxDepth || got.ContextV2Budget != want.ContextV2Budget ||
		got.ContextV2Window != want.ContextV2Window || got.ShellEnv != want.ShellEnv {
		t.Fatalf("round-trip mismatch:\n got %+v\nwant %+v", got, want)
	}
	if p := filepath.Join(home, ".agent", "config.json"); !fileExists(p) {
		t.Fatalf("config file missing at %s", p)
	}
}

func TestLoadMissing(t *testing.T) {
	testHome(t)
	_, found, err := Load()
	if err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if found {
		t.Fatal("found = true for missing config")
	}
}

func TestLoadRejectsMalformedAndWrongTypes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"syntax", `{"verify_command": "go test ./...",}`, "byte"},
		{"wrong type", `{"max_tokens": "many"}`, "byte"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			p := filepath.Join(home, ".agent", "config.json")
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSaveBacksUpExistingBytes(t *testing.T) {
	home := testHome(t)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte("{\"api_key\":\"keep-me\",\"bogus\":1}\n")
	if err := os.WriteFile(p, original, 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := Save(Config{Model: "new"})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if backup != p+".bak" {
		t.Fatalf("backup = %q, want %q", backup, p+".bak")
	}
	got, _ := os.ReadFile(backup)
	if string(got) != string(original) {
		t.Fatalf("backup = %q, want original bytes", got)
	}
	live, _ := os.ReadFile(p)
	if strings.Contains(string(live), "keep-me") || strings.Contains(string(live), "bogus") {
		t.Fatalf("rewritten config retained old content: %s", live)
	}
}

func TestUnknownKeysSorted(t *testing.T) {
	got := UnknownKeys([]byte(`{"model":"m","bogus":1,"// note":"keep"}`))
	if len(got) != 2 || got[0] != "// note" || got[1] != "bogus" {
		t.Fatalf("UnknownKeys = %v", got)
	}
	if !KnownKeys()["model"] {
		t.Fatal("KnownKeys omitted model")
	}
}

func TestSetValueUsesFieldType(t *testing.T) {
	cfg, err := SetValue(Config{}, "model", "4711")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "4711" {
		t.Fatalf("model = %q", cfg.Model)
	}
	cfg, err = SetValue(cfg, "max_tokens", "16384")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxTokens != 16384 {
		t.Fatalf("max_tokens = %d", cfg.MaxTokens)
	}
	cfg, err = SetValue(cfg, "context_v2", "false")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 == nil || *cfg.ContextV2 {
		t.Fatalf("context_v2 = %v", cfg.ContextV2)
	}
	cfg, err = SetValue(cfg, "protected", `[".env","secrets/*"]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Protected) != 2 || cfg.Protected[1] != "secrets/*" {
		t.Fatalf("protected = %v", cfg.Protected)
	}
}

func TestSetValueRejectsBadInput(t *testing.T) {
	for _, tc := range []struct {
		key, value, want string
	}{
		{"max_tokens", "many", "whole number"},
		{"max_tokens", "-5", "at least 0"},
		{"no_checkpoints", "yes", "true or false"},
		{"protected", "not-json", "JSON string array"},
		{"missing", "x", "unknown config key"},
	} {
		if _, err := SetValue(Config{}, tc.key, tc.value); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("SetValue(%q, %q) error = %v, want %q", tc.key, tc.value, err, tc.want)
		}
	}
}

func TestUnsetValueResetsField(t *testing.T) {
	ctx := false
	cfg := Config{Model: "m", MaxTokens: 100, ContextV2: &ctx}
	cfg, err := UnsetValue(cfg, "model")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "" || cfg.MaxTokens != 100 {
		t.Fatalf("unset changed wrong fields: %+v", cfg)
	}
	cfg, err = UnsetValue(cfg, "context_v2")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 != nil {
		t.Fatalf("context_v2 = %v, want nil", cfg.ContextV2)
	}
}

func TestMergeMCPServerConfig(t *testing.T) {
	existing := MCPServerConfig{
		Command: "old", Args: []string{"old"},
		Env: map[string]string{"A": "B"}, Headers: map[string]string{"X-Test": "yes"},
		ReadOnly: true, AutoApproveTools: []string{"search"}, DisabledTools: []string{"delete"},
	}
	merged := MergeMCPServerConfig(existing, MCPServerConfig{Command: "new", Args: []string{"serve"}}, false)
	if merged.Command != "new" || len(merged.Args) != 1 || merged.Args[0] != "serve" {
		t.Fatalf("merged transport = %+v", merged)
	}
	if merged.Env["A"] != "B" || merged.Headers["X-Test"] != "yes" ||
		!merged.ReadOnly || merged.AutoApproveTools[0] != "search" || merged.DisabledTools[0] != "delete" {
		t.Fatalf("merge lost fields: %+v", merged)
	}
	replaced := MergeMCPServerConfig(existing, MCPServerConfig{URL: "https://example.test"}, true)
	if replaced.URL == "" || replaced.Command != "" || replaced.ReadOnly || replaced.Env != nil {
		t.Fatalf("replace retained old fields: %+v", replaced)
	}
}

func TestValidate(t *testing.T) {
	notify := -1
	for _, cfg := range []Config{
		{MaxTokens: -1},
		{NotifySec: &notify},
		{MCPServers: map[string]MCPServerConfig{"bad": {Auth: "invalid"}}},
		{MCPServers: map[string]MCPServerConfig{"oauth": {Auth: "oauth", Token: "t"}}},
		{MCPServers: map[string]MCPServerConfig{"none": {Auth: "none", TokenEnv: "TOKEN"}}},
	} {
		if err := Validate(cfg); err == nil {
			t.Errorf("Validate(%+v) passed", cfg)
		}
	}
	if err := Validate(Config{MCPServers: map[string]MCPServerConfig{
		"legacy": {Token: "t"},
		"oauth":  {Auth: "oauth"},
		"none":   {Auth: "none"},
	}}); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestRedacted(t *testing.T) {
	cfg := Config{
		APIKey: "secret",
		MCPServers: map[string]MCPServerConfig{
			"remote": {
				Token: "token", TokenEnv: "TOKEN",
				Args:          []string{"serve"},
				Env:           map[string]string{"A": "B"},
				Headers:       map[string]string{"Authorization": "secret", "X-Key": "secret"},
				ReadOnlyTools: []string{"search"},
			},
		},
	}
	got := Redacted(cfg)
	if got.APIKey != "[redacted]" {
		t.Fatalf("APIKey = %q", got.APIKey)
	}
	server := got.MCPServers["remote"]
	if server.Token != "[redacted]" || server.TokenEnv != "[redacted]" ||
		server.Headers["Authorization"] != "[redacted]" || server.Headers["X-Key"] != "[redacted]" {
		t.Fatalf("redacted server = %+v", server)
	}
	if cfg.APIKey != "secret" || cfg.MCPServers["remote"].Headers["Authorization"] != "secret" {
		t.Fatal("Redacted mutated the input config")
	}
	server.Args = append(server.Args, "injected")
	server.Env["A"] = "changed"
	server.ReadOnlyTools[0] = "changed"
	if cfg.MCPServers["remote"].Args[0] != "serve" ||
		cfg.MCPServers["remote"].Env["A"] != "B" ||
		cfg.MCPServers["remote"].ReadOnlyTools[0] != "search" {
		t.Fatal("Redacted retained references to input slices or maps")
	}
}

func TestMCPAuthAndBearerToken(t *testing.T) {
	for _, tc := range []struct {
		cfg  MCPServerConfig
		want string
	}{
		{MCPServerConfig{Token: "t"}, "api_key"},
		{MCPServerConfig{TokenEnv: "TOKEN"}, "api_key"},
		{MCPServerConfig{URL: "https://example.test"}, "oauth"},
		{MCPServerConfig{Auth: "api_key", Token: "t"}, "api_key"},
		{MCPServerConfig{Auth: "oauth"}, "oauth"},
		{MCPServerConfig{Auth: "none"}, "none"},
		{MCPServerConfig{Auth: " NONE "}, "none"},
	} {
		if got := tc.cfg.EffectiveAuthMode(); got != tc.want {
			t.Errorf("EffectiveAuthMode(%+v) = %q, want %q", tc.cfg, got, tc.want)
		}
	}
	t.Setenv("COMPUTAH_CONFIG_TEST_TOKEN", "from-env")
	token, err := (MCPServerConfig{TokenEnv: "COMPUTAH_CONFIG_TEST_TOKEN"}).MCPBearerToken()
	if err != nil || token != "from-env" {
		t.Fatalf("MCPBearerToken env = %q, %v", token, err)
	}
	if _, err := (MCPServerConfig{TokenEnv: "COMPUTAH_CONFIG_MISSING_TOKEN"}).MCPBearerToken(); err == nil {
		t.Fatal("missing token environment variable passed")
	}
}

func TestValidateShellEnv(t *testing.T) {
	for _, value := range []string{"", "login", "inherit", " LOGIN "} {
		if err := Validate(Config{ShellEnv: value}); err != nil {
			t.Fatalf("Validate(%q): %v", value, err)
		}
	}
	if err := Validate(Config{ShellEnv: "profile"}); err == nil {
		t.Fatal("invalid shell_env was accepted")
	}
}

func TestSetValueRoundTripJSON(t *testing.T) {
	home := testHome(t)
	cfg, err := SetValue(Config{}, "model", "4711")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, ".agent", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["model"] != "4711" {
		t.Fatalf("model JSON = %#v", raw["model"])
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
