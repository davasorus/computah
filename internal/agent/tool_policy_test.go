package agent

import "testing"

func TestMCPToolPolicyRequiresExplicitClassification(t *testing.T) {
	cfg := MCPServerConfig{}
	allowed, readOnly, autoApprove := mcpToolPolicy(cfg, "delete", "srv_delete")
	if !allowed || readOnly || autoApprove {
		t.Fatalf("unclassified MCP tool = allowed %v, read-only %v, auto-approved %v", allowed, readOnly, autoApprove)
	}

	cfg.ReadOnlyTools = []string{"srv_status"}
	_, readOnly, autoApprove = mcpToolPolicy(cfg, "status", "srv_status")
	if !readOnly || autoApprove {
		t.Fatalf("read_only_tools must grant read-only access without skipping approval: read-only %v, auto-approved %v", readOnly, autoApprove)
	}

	cfg = MCPServerConfig{AutoApproveTools: []string{"delete"}}
	_, readOnly, autoApprove = mcpToolPolicy(cfg, "delete", "srv_delete")
	if readOnly || !autoApprove {
		t.Fatalf("auto_approve_tools must skip prompts without read-only access: read-only %v, auto-approved %v", readOnly, autoApprove)
	}

	cfg.DisabledTools = []string{"srv_delete"}
	allowed, _, _ = mcpToolPolicy(cfg, "delete", "srv_delete")
	if allowed {
		t.Fatal("disabled_tools must prevent registration")
	}

	cfg = MCPServerConfig{ReadOnly: true}
	_, readOnly, autoApprove = mcpToolPolicy(cfg, "delete", "srv_delete")
	if !readOnly || autoApprove {
		t.Fatalf("server read_only must classify all tools: read-only %v, auto-approved %v", readOnly, autoApprove)
	}
}

func TestCommandToolPolicyUsesExplicitConfig(t *testing.T) {
	oldReadOnly := append([]string(nil), commandToolReadOnlyNames...)
	oldAutoApprove := append([]string(nil), commandToolAutoApproveNames...)
	t.Cleanup(func() {
		commandToolReadOnlyNames = oldReadOnly
		commandToolAutoApproveNames = oldAutoApprove
	})

	commandToolReadOnlyNames = []string{"status"}
	commandToolAutoApproveNames = []string{"deploy"}

	if readOnly, autoApprove := commandToolPolicy("status"); !readOnly || autoApprove {
		t.Fatalf("read_only_tools policy = read-only %v, auto-approved %v", readOnly, autoApprove)
	}
	if readOnly, autoApprove := commandToolPolicy("deploy"); readOnly || !autoApprove {
		t.Fatalf("auto_approve_tools policy = read-only %v, auto-approved %v", readOnly, autoApprove)
	}
	if readOnly, autoApprove := commandToolPolicy("unclassified"); readOnly || autoApprove {
		t.Fatalf("unclassified command tool = read-only %v, auto-approved %v", readOnly, autoApprove)
	}
}
