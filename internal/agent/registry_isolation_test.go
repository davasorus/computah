package agent

import "testing"

func TestRuntimeToolRegistryClonePreservesOwnersAndReadOnly(t *testing.T) {
	saved := SnapshotRegistry()
	t.Cleanup(func() { RestoreRegistry(saved) })

	registerTools(Tool{Name: "clone_builtin", Desc: "built-in"})
	setToolReadOnly("clone_builtin", true)
	replaceOwnedTools("mcp:clone", []Tool{{Name: "clone_remote", Desc: "remote"}}, map[string]bool{"clone_remote": true})

	rt := NewRuntime()
	builtin, ok := rt.ToolRegistry().lookup("clone_builtin")
	if !ok || builtin.Desc != "built-in" {
		t.Fatalf("cloned built-in = %+v, %v", builtin, ok)
	}
	if !rt.ToolRegistry().isReadOnly("clone_builtin") {
		t.Fatal("cloned built-in lost its read-only classification")
	}
	remote, ok := rt.ToolRegistry().lookup("clone_remote")
	if !ok || remote.Owner != "mcp:clone" {
		t.Fatalf("cloned MCP tool = %+v, %v", remote, ok)
	}
	if !rt.ToolRegistry().isReadOnly("clone_remote") {
		t.Fatal("cloned MCP tool lost its read-only classification")
	}

	// Mutating the clone must not affect the default registry.
	rt.ToolRegistry().register(Tool{Name: "clone_local"})
	if _, ok := DefaultRuntime().ToolRegistry().lookup("clone_local"); ok {
		t.Fatal("runtime-local tool leaked into the default registry")
	}
	if _, ok := rt.ToolRegistry().lookup("clone_remote"); !ok {
		t.Fatal("runtime-local registration removed an existing tool")
	}
}

func TestRegistrySnapshotRestoreIncludesOwnership(t *testing.T) {
	saved := SnapshotRegistry()
	t.Cleanup(func() { RestoreRegistry(saved) })

	replaceOwnedTools("mcp:snapshot", []Tool{{Name: "snapshot_remote"}}, map[string]bool{"snapshot_remote": true})
	snapshot := SnapshotRegistry()
	unregisterOwnedTools("mcp:snapshot")
	if _, ok := lookupRegisteredTool("snapshot_remote"); ok {
		t.Fatal("snapshot setup did not remove the remote tool")
	}

	RestoreRegistry(snapshot)
	tool, ok := lookupRegisteredTool("snapshot_remote")
	if !ok || tool.Owner != "mcp:snapshot" {
		t.Fatalf("restored tool = %+v, %v", tool, ok)
	}
	if !toolIsReadOnly("snapshot_remote") {
		t.Fatal("restored snapshot lost read-only classification")
	}
}
