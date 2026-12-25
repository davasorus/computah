package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetConfigValueUsesTargetFieldType(t *testing.T) {
	cfg, err := SetConfigValue(Config{}, "model", "4711")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "4711" {
		t.Fatalf("model = %q, want numeric text", cfg.Model)
	}
	cfg, err = SetConfigValue(cfg, "max_tokens", "16384")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxTokens != 16384 {
		t.Fatalf("max_tokens = %d", cfg.MaxTokens)
	}
	cfg, err = SetConfigValue(cfg, "context_v2", "false")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 == nil || *cfg.ContextV2 {
		t.Fatalf("context_v2 = %v, want false pointer", cfg.ContextV2)
	}
	cfg, err = SetConfigValue(cfg, "protected", `[".env","secrets/*"]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Protected) != 2 || cfg.Protected[1] != "secrets/*" {
		t.Fatalf("protected = %v", cfg.Protected)
	}
}

func TestSetConfigValueRejectsBadTypesAndRanges(t *testing.T) {
	for _, tc := range []struct {
		key, value, want string
	}{
		{"max_tokens", "many", "whole number"},
		{"max_tokens", "-5", "at least 0"},
		{"no_checkpoints", "yes", "true or false"},
		{"protected", "not-json", "JSON string array"},
		{"missing", "x", "unknown config key"},
	} {
		_, err := SetConfigValue(Config{}, tc.key, tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s %q error = %v, want %q", tc.key, tc.value, err, tc.want)
		}
	}
}

func TestUnsetConfigValueResetsField(t *testing.T) {
	cfg := Config{Model: "m", MaxTokens: 100, ContextV2: boolPtrForTest(false)}
	cfg, err := UnsetConfigValue(cfg, "model")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "" || cfg.MaxTokens != 100 {
		t.Fatalf("unset changed the wrong fields: %+v", cfg)
	}
	cfg, err = UnsetConfigValue(cfg, "context_v2")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ContextV2 != nil {
		t.Fatalf("context_v2 = %v, want nil", cfg.ContextV2)
	}
}

func TestSaveConfigBacksUpExistingFile(t *testing.T) {
	home := withTempHome(t)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte("{\"api_key\":\"keep-me\"}\n")
	if err := os.WriteFile(p, original, 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := SaveConfig(Config{Model: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if backup != p+".bak" {
		t.Fatalf("backup = %q", backup)
	}
	got, _ := os.ReadFile(backup)
	if string(got) != string(original) {
		t.Fatalf("backup = %q, want original bytes", got)
	}
	data, _ := os.ReadFile(p)
	if strings.Contains(string(data), "keep-me") {
		t.Fatal("new config retained the old key")
	}
}

func TestSaveConfigAtomicLeavesNoTempFile(t *testing.T) {
	home := withTempHome(t)
	if _, err := SaveConfig(Config{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(home, ".agent", ".config-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary config files remain: %v", matches)
	}
}

func TestMergeMCPServerConfigKeepsUnflaggedFields(t *testing.T) {
	existing := MCPServerConfig{
		Command:          "old",
		Args:             []string{"old"},
		Env:              map[string]string{"A": "B"},
		Headers:          map[string]string{"X-Test": "yes"},
		ReadOnly:         true,
		AutoApproveTools: []string{"search"},
		DisabledTools:    []string{"delete"},
	}
	merged := MergeMCPServerConfig(existing, MCPServerConfig{Command: "new", Args: []string{"serve"}}, false)
	if merged.Command != "new" || len(merged.Args) != 1 || merged.Args[0] != "serve" {
		t.Fatalf("merged transport = %+v", merged)
	}
	if merged.Env["A"] != "B" || merged.Headers["X-Test"] != "yes" {
		t.Fatalf("merge lost env or headers: %+v", merged)
	}
	if !merged.ReadOnly || merged.AutoApproveTools[0] != "search" || merged.DisabledTools[0] != "delete" {
		t.Fatalf("merge lost tool policy: %+v", merged)
	}
}

func TestMergeMCPServerConfigReplaceDropsOldFields(t *testing.T) {
	existing := MCPServerConfig{Command: "old", ReadOnly: true, Env: map[string]string{"A": "B"}}
	merged := MergeMCPServerConfig(existing, MCPServerConfig{URL: "https://example.test"}, true)
	if merged.URL == "" || merged.Command != "" || merged.ReadOnly || merged.Env != nil {
		t.Fatalf("replace retained old fields: %+v", merged)
	}
}

func TestValidateConfigCatchesNegativeValues(t *testing.T) {
	if err := ValidateConfig(Config{MaxTokens: -1}); err == nil {
		t.Fatal("negative max_tokens passed validation")
	}
	notify := -1
	if err := ValidateConfig(Config{NotifySec: &notify}); err == nil {
		t.Fatal("negative notify_sec passed validation")
	}
}

func TestConfigValueRoundTripJSON(t *testing.T) {
	withTempHome(t)
	cfg, err := SetConfigValue(Config{}, "model", "4711")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".agent", "config.json"))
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

func boolPtrForTest(v bool) *bool { return &v }
