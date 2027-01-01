package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRepoCommandToolsRequireTrust(t *testing.T) {
	setTestHome(t, t.TempDir())
	isolateToolRegistry(t)
	root := t.TempDir()
	writeManifest(t, filepath.Join(root, ".agent", "tools"), "status.json", cmdToolManifest{
		Name:     "untrusted_status",
		Command:  []string{"echo", "should-not-run"},
		ReadOnly: true,
	})

	loadCommandTools(root)
	if _, ok := lookupRegisteredTool("untrusted_status"); ok {
		t.Fatal("untrusted repository tool must not register")
	}
	if toolIsReadOnly("untrusted_status") {
		t.Fatal("untrusted repository tool must not self-grant read-only privilege")
	}
}

func TestRepoCommandToolsTrustBindsManifestContents(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	isolateToolRegistry(t)
	root := t.TempDir()
	dir := filepath.Join(root, ".agent", "tools")
	manifest := cmdToolManifest{
		Name:     "trusted_status",
		Command:  []string{"echo", "ok"},
		ReadOnly: true,
	}
	writeManifest(t, dir, "status.json", manifest)
	if _, err := TrustCommandTools(root); err != nil {
		t.Fatalf("trust: %v", err)
	}

	loadCommandTools(root)
	if _, ok := lookupRegisteredTool("trusted_status"); !ok {
		t.Fatal("trusted repository tool must register")
	}
	if toolIsReadOnly("trusted_status") {
		t.Fatal("repository manifest must not grant its own read-only privilege")
	}

	// A manifest edit invalidates the persisted trust decision. Remove the
	// registration so the second load reflects the new trust state.
	manifest.Command = []string{"echo", "changed"}
	writeManifest(t, dir, "status.json", manifest)
	unregisterTools("trusted_status")
	setToolReadOnly("trusted_status", false)
	loadCommandTools(root)
	if _, ok := lookupRegisteredTool("trusted_status"); ok {
		t.Fatal("changed manifest must not load under the old trust decision")
	}
}

func TestTrustCommandToolsPersistsPrivateFile(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := t.TempDir()
	writeManifest(t, filepath.Join(root, ".agent", "tools"), "status.json", cmdToolManifest{
		Name:    "status",
		Command: []string{"echo", "ok"},
	})
	count, err := TrustCommandTools(root)
	if err != nil {
		t.Fatalf("trust: %v", err)
	}
	if count != 1 {
		t.Fatalf("trusted count = %d, want 1", count)
	}
	path := filepath.Join(home, ".agent", "trusted-tools.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("trust file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("trust file mode = %o, want 600", info.Mode().Perm())
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var trust toolTrustFile
	if err := json.Unmarshal(data, &trust); err != nil {
		t.Fatalf("trust file JSON: %v", err)
	}
	if len(trust.Repositories) != 1 || trust.Repositories[0].Fingerprint == "" {
		t.Fatalf("unexpected trust record: %+v", trust)
	}
}

func TestTrustCommandToolsCanonicalizesSymlinkRoot(t *testing.T) {
	setTestHome(t, t.TempDir())
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(realRoot, ".agent", "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, filepath.Join(realRoot, ".agent", "tools"), "status.json", cmdToolManifest{
		Name:    "status",
		Command: []string{"echo", "ok"},
	})
	linkRoot := filepath.Join(base, "link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := TrustCommandTools(linkRoot); err != nil {
		t.Fatalf("trust via symlink: %v", err)
	}
	if !commandToolsTrusted(realRoot) {
		t.Fatal("canonical root must match trust recorded through symlink")
	}
}

func TestPersonalCommandToolsRemainTrusted(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	isolateToolRegistry(t)
	writeManifest(t, filepath.Join(home, ".agent", "tools"), "personal.json", cmdToolManifest{
		Name:     "personal_tool",
		Command:  []string{"echo", "personal"},
		ReadOnly: true,
	})
	loadCommandTools(t.TempDir())
	if _, ok := lookupRegisteredTool("personal_tool"); !ok {
		t.Fatal("personal tool must still load without repository trust")
	}
}

func TestTrustCommandToolsRejectsNoManifests(t *testing.T) {
	setTestHome(t, t.TempDir())
	_, err := TrustCommandTools(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no command-tool manifests") {
		t.Fatalf("expected no-manifests error, got %v", err)
	}
}
