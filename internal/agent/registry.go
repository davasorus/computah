// toolRegistry is the per-Runtime tool table. The package-level registry
// variables remain as compatibility storage for the default Runtime; new
// code should use a Runtime's registry so two sessions in one process cannot
// observe each other's MCP tools.
package agent

import (
	"github.com/davasorus/computah/internal/toolregistry"
)

// toolRegistry owns the registered tools, their schemas, and the read-only
// classification for one Runtime. A legacy registry delegates to the
// package-level storage used by existing tests.
type toolRegistry struct {
	legacy bool
	store  *toolregistry.Registry[Tool]
}

func newToolRegistry() *toolRegistry {
	return &toolRegistry{
		store: toolregistry.New(
			func(t Tool) string { return t.Name },
			toolSchema,
		),
	}
}

func toolSchema(t Tool) map[string]any {
	if t.RawSchema != nil {
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Desc,
				"parameters":  sanitizeSchema(t.RawSchema),
			},
		}
	}
	return toolDef(t.Name, t.Desc, t.Props, t.Required)
}

// defaultToolRegistry is the compatibility view of the package-level
// registry. New runtimes created with NewRuntime get isolated registries;
// the default runtime and legacy callers use this one.
var defaultToolRegistry = &toolRegistry{legacy: true, store: newToolRegistry().store}

func (r *toolRegistry) replaceOwned(owner string, ts []Tool, readOnly map[string]bool) []string {
	if r == nil || r.legacy {
		return replaceOwnedTools(owner, ts, readOnly)
	}
	return r.store.ReplaceOwned(owner, ts, readOnly)
}

func (r *toolRegistry) unregisterOwned(owner string, names ...string) {
	if r == nil || r.legacy {
		unregisterOwnedTools(owner, names...)
		return
	}
	r.store.UnregisterOwned(owner, names...)
}

func (r *toolRegistry) register(ts ...Tool) {
	if r == nil || r.legacy {
		registerTools(ts...)
		return
	}
	r.store.Register(ts...)
}

func (r *toolRegistry) lookup(name string) (Tool, bool) {
	if r == nil || r.legacy {
		return lookupRegisteredTool(name)
	}
	return r.store.Lookup(name)
}

func (r *toolRegistry) canClaim(owner, name string) bool {
	if r == nil || r.legacy {
		return canClaimToolName(owner, name)
	}
	return r.store.CanClaim(owner, name)
}

func (r *toolRegistry) snapshot() []Tool {
	if r == nil || r.legacy {
		return registeredTools()
	}
	return r.store.Snapshot()
}

func (r *toolRegistry) isReadOnly(name string) bool {
	if r == nil || r.legacy {
		return toolIsReadOnly(name)
	}
	return r.store.IsReadOnly(name)
}

func (r *toolRegistry) readOnlySnapshot() map[string]bool {
	if r == nil || r.legacy {
		registryMu.RLock()
		defer registryMu.RUnlock()
		out := make(map[string]bool, len(readOnlyTools))
		for name, ro := range readOnlyTools {
			if ro {
				out[name] = true
			}
		}
		return out
	}
	return r.store.ReadOnlySnapshot()
}

func (r *toolRegistry) setReadOnly(name string, readOnly bool) {
	if r == nil || r.legacy {
		setToolReadOnly(name, readOnly)
		return
	}
	r.store.SetReadOnly(name, readOnly)
}

func (r *toolRegistry) currentTools(policy turnPolicy) []map[string]any {
	if r == nil || r.legacy {
		return legacyCurrentTools(policy)
	}
	if policy.noTools {
		return nil
	}
	if policy.plan {
		return r.store.ReadOnlySchemas()
	}
	return r.store.Schemas()
}

func (r *toolRegistry) buildSchemas() {
	if r == nil || r.legacy {
		buildToolSchemas()
		return
	}
	r.store.RebuildSchemas()
}
