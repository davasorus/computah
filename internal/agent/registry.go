// toolRegistry is the per-Runtime tool table. The package-level registry
// variables remain as compatibility storage for the default Runtime; new
// code should use a Runtime's registry so two sessions in one process cannot
// observe each other's MCP tools.
package agent

import "sync"

// toolRegistry owns the registered tools, their schemas, and the read-only
// classification for one Runtime. A legacy registry delegates to the
// package-level storage used by existing tests.
type toolRegistry struct {
	legacy bool

	mu       sync.RWMutex
	tools    []Tool
	byName   map[string]Tool
	schemas  []map[string]any
	readOnly map[string]bool
}

func newToolRegistry() *toolRegistry {
	return &toolRegistry{byName: map[string]Tool{}, readOnly: map[string]bool{}}
}

// defaultToolRegistry is the compatibility view of the package-level
// registry. New runtimes created with NewRuntime get isolated registries;
// the default runtime and legacy callers use this one.
var defaultToolRegistry = &toolRegistry{legacy: true}

func (r *toolRegistry) replaceOwned(owner string, ts []Tool, readOnly map[string]bool) []string {
	if r == nil || r.legacy {
		return replaceOwnedTools(owner, ts, readOnly)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeOwnedLocked(owner)
	var skipped []string
	for _, t := range ts {
		if current, exists := r.byName[t.Name]; exists && current.owner != owner {
			skipped = append(skipped, t.Name)
			continue
		}
		t.owner = owner
		r.registerLocked(t)
		if readOnly[t.Name] {
			r.readOnly[t.Name] = true
		} else {
			delete(r.readOnly, t.Name)
		}
	}
	r.buildSchemasLocked()
	return skipped
}

func (r *toolRegistry) unregisterOwned(owner string, names ...string) {
	if r == nil || r.legacy {
		unregisterOwnedTools(owner, names...)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(names) == 0 {
		r.removeOwnedLocked(owner)
	} else {
		r.removeOwnedNamesLocked(owner, names)
	}
	r.buildSchemasLocked()
}

func (r *toolRegistry) removeOwnedLocked(owner string) {
	kept := r.tools[:0]
	for _, t := range r.tools {
		if t.owner == owner {
			r.deleteOwnedIndexLocked(owner, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	r.tools = kept
}

func (r *toolRegistry) removeOwnedNamesLocked(owner string, names []string) {
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
	}
	kept := r.tools[:0]
	for _, t := range r.tools {
		if t.owner == owner && drop[t.Name] {
			r.deleteOwnedIndexLocked(owner, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	r.tools = kept
}

func (r *toolRegistry) deleteOwnedIndexLocked(owner, name string) {
	t, ok := r.byName[name]
	if !ok || t.owner != owner {
		return
	}
	delete(r.byName, name)
	delete(r.readOnly, name)
}

func (r *toolRegistry) registerLocked(t Tool) {
	if _, exists := r.byName[t.Name]; !exists {
		r.tools = append(r.tools, t)
	} else {
		for i := range r.tools {
			if r.tools[i].Name == t.Name {
				r.tools[i] = t
				break
			}
		}
	}
	r.byName[t.Name] = t
}

func (r *toolRegistry) register(ts ...Tool) {
	if r == nil || r.legacy {
		registerTools(ts...)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range ts {
		t.owner = ""
		r.registerLocked(t)
	}
	r.buildSchemasLocked()
}

func (r *toolRegistry) unregister(names ...string) {
	if r == nil || r.legacy {
		unregisterTools(names...)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
		delete(r.byName, n)
		delete(r.readOnly, n)
	}
	kept := r.tools[:0]
	for _, t := range r.tools {
		if !drop[t.Name] {
			kept = append(kept, t)
		}
	}
	r.tools = kept
	r.buildSchemasLocked()
}

func (r *toolRegistry) lookup(name string) (Tool, bool) {
	if r == nil || r.legacy {
		return lookupRegisteredTool(name)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byName[name]
	return t, ok
}

func (r *toolRegistry) canClaim(owner, name string) bool {
	if r == nil || r.legacy {
		return canClaimToolName(owner, name)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byName[name]
	return !ok || t.owner == owner
}

func (r *toolRegistry) snapshot() []Tool {
	if r == nil || r.legacy {
		return registeredTools()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, len(r.tools))
	copy(out, r.tools)
	return out
}

func (r *toolRegistry) isReadOnly(name string) bool {
	if r == nil || r.legacy {
		return toolIsReadOnly(name)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.readOnly[name]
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
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]bool, len(r.readOnly))
	for name, ro := range r.readOnly {
		if ro {
			out[name] = true
		}
	}
	return out
}

func (r *toolRegistry) setReadOnly(name string, readOnly bool) {
	if r == nil || r.legacy {
		setToolReadOnly(name, readOnly)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if readOnly {
		r.readOnly[name] = true
	} else {
		delete(r.readOnly, name)
	}
}

func (r *toolRegistry) currentTools(policy turnPolicy) []map[string]any {
	if r == nil || r.legacy {
		return legacyCurrentTools(policy)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if policy.noTools {
		return nil
	}
	if !policy.plan {
		out := make([]map[string]any, len(r.schemas))
		copy(out, r.schemas)
		return out
	}
	var ro []map[string]any
	for _, t := range r.schemas {
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		if r.readOnly[name] {
			ro = append(ro, t)
		}
	}
	return ro
}

func (r *toolRegistry) buildSchemas() {
	if r == nil || r.legacy {
		buildToolSchemas()
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buildSchemasLocked()
}

func (r *toolRegistry) buildSchemasLocked() {
	r.schemas = r.schemas[:0]
	for _, t := range r.tools {
		if t.RawSchema != nil {
			r.schemas = append(r.schemas, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Desc,
					"parameters":  sanitizeSchema(t.RawSchema),
				},
			})
			continue
		}
		r.schemas = append(r.schemas, toolDef(t.Name, t.Desc, t.Props, t.Required))
	}
}

// reset replaces all registry state, matching the old resetToolRegistry
// behavior used by tests.
func (r *toolRegistry) reset() {
	if r == nil || r.legacy {
		registryMu.Lock()
		registry, toolByName = nil, map[string]Tool{}
		tools = nil
		readOnlyTools = map[string]bool{}
		registryMu.Unlock()
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools = nil
	r.byName = map[string]Tool{}
	r.schemas = nil
	r.readOnly = map[string]bool{}
}
