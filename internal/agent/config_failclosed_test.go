package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func TestLoadConfigRejectsMalformedFile(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"verify_command": "go test ./...",}`)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(); err == nil {
		t.Fatal("malformed config must be rejected")
	}
	_, _, err := LoadConfigFrom()
	if err == nil || !strings.Contains(err.Error(), "byte") {
		t.Fatalf("error must include a byte offset: %v", err)
	}
}

func TestLoadConfigRejectsWrongType(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"max_tokens": "many"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(); err == nil {
		t.Fatal("wrongly typed config must be rejected")
	}
}

func TestLoadConfigWarnsUnknownNonCommentKeys(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	p := filepath.Join(home, ".agent", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"model":"m","bogus":1,"// note":"keep"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	unsub := core.Bus.Subscribe(core.SubscriberFunc(func(e core.Event) {
		if e.Kind == core.EvStatus {
			got += e.Text
		}
	}))
	t.Cleanup(unsub)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("valid config with unknown keys must load: %v", err)
	}
	if cfg.Model != "m" {
		t.Fatalf("model = %q, want m", cfg.Model)
	}
	if !strings.Contains(got, "bogus") {
		t.Fatalf("unknown key was not reported: %q", got)
	}
	if strings.Contains(got, "// note") {
		t.Fatalf("comment key must not be warned: %q", got)
	}
}

func TestConfigParseErrorIncludesOffset(t *testing.T) {
	var m map[string]any
	err := json.Unmarshal([]byte(`{"x":1,}`), &m)
	if err == nil {
		t.Fatal("expected a syntax error")
	}
	out := configParseError("/tmp/config.json", err).Error()
	if !strings.Contains(out, "byte") || !strings.Contains(out, "/tmp/config.json") {
		t.Fatalf("unexpected error: %q", out)
	}
}
