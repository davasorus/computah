// toolRegistry is the per-Runtime tool table. The default Runtime and all
// new runtimes use the same storage implementation, so two sessions in one
// process cannot observe each other's MCP tools.
package agent

import (
	"github.com/davasorus/computah/internal/toolregistry"
)

// toolRegistry owns the registered tools, their schemas, and the read-only
// classification for one Runtime. The package-level compatibility wrappers
// delegate to the default Runtime's registry.
type toolRegistry struct {
	store *toolregistry.Registry[Tool]
}

func (r *toolRegistry) replaceAll(entries []toolregistry.Entry[Tool], readOnly map[string]bool) {
	r.store.ReplaceAll(entries, readOnly)
}

func (r *toolRegistry) snapshotState() ([]toolregistry.Entry[Tool], map[string]bool) {
	return r.store.SnapshotState()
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

// defaultToolRegistry is the process-wide compatibility registry. It is
// populated during package initialization, then cloned by each NewRuntime.
var defaultToolRegistry = newToolRegistry()

func (r *toolRegistry) replaceOwned(owner string, ts []Tool, readOnly map[string]bool) []string {
	// The storage package keeps ownership in its index. Mirror it into the
	// value so snapshots and clones preserve provider ownership.
	values := append([]Tool(nil), ts...)
	for i := range values {
		values[i].Owner = owner
	}
	return r.store.ReplaceOwned(owner, values, readOnly)
}

func (r *toolRegistry) unregisterOwned(owner string, names ...string) {
	r.store.UnregisterOwned(owner, names...)
}

func (r *toolRegistry) register(ts ...Tool) {
	// Built-ins, command tools, and external registrations are unowned.
	// Preserve ownership only through replaceOwned. Copy the slice so the
	// caller's Tool values are not modified.
	values := append([]Tool(nil), ts...)
	for i := range values {
		values[i].Owner = ""
	}
	r.store.Register(values...)
}

func (r *toolRegistry) lookup(name string) (Tool, bool) {
	return r.store.Lookup(name)
}

func (r *toolRegistry) canClaim(owner, name string) bool {
	return r.store.CanClaim(owner, name)
}

func (r *toolRegistry) snapshot() []Tool {
	return r.store.Snapshot()
}

func (r *toolRegistry) entries() []toolregistry.Entry[Tool] {
	return r.store.Entries()
}

func (r *toolRegistry) isReadOnly(name string) bool {
	return r.store.IsReadOnly(name)
}

func (r *toolRegistry) readOnlySnapshot() map[string]bool {
	return r.store.ReadOnlySnapshot()
}

func (r *toolRegistry) setReadOnly(name string, readOnly bool) {
	r.store.SetReadOnly(name, readOnly)
}

func (r *toolRegistry) currentTools(policy turnPolicy) []map[string]any {
	if policy.noTools {
		return nil
	}
	if policy.plan {
		return r.store.ReadOnlySchemas()
	}
	return r.store.Schemas()
}

func (r *toolRegistry) buildSchemas() {
	r.store.RebuildSchemas()
}

func (r *toolRegistry) reset() {
	r.store.ReplaceAll(nil, nil)
}

func (r *toolRegistry) remove(names ...string) {
	r.store.Remove(names...)
}
