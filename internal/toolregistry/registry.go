// Package toolregistry stores named tool values, owner-scoped replacements,
// read-only classifications, and schema snapshots. It does not execute tools
// or own runtime, session, or presentation state.
package toolregistry

import "sync"

// Entry is an owned registry value. Owner is empty for built-in and command
// tools. Callers use snapshots to clone a registry without losing ownership.
type Entry[T any] struct {
	Value T
	Owner string
}

// Registry is safe for concurrent readers and owner-scoped updates.
type Registry[T any] struct {
	nameOf   func(T) string
	schemaOf func(T) map[string]any

	mu       sync.RWMutex
	entries  []entry[T]
	byName   map[string]entry[T]
	readOnly map[string]bool
}

type entry[T any] struct {
	value  T
	owner  string
	schema map[string]any
}

// New creates an empty registry. nameOf supplies the stable tool name and
// schemaOf builds the model-facing definition for one value.
func New[T any](nameOf func(T) string, schemaOf func(T) map[string]any) *Registry[T] {
	return &Registry[T]{
		nameOf:   nameOf,
		schemaOf: schemaOf,
		byName:   map[string]entry[T]{},
		readOnly: map[string]bool{},
	}
}

// ReplaceAll replaces the complete registry contents, including owners and
// read-only classifications. It supports compatibility snapshots and clones.
func (r *Registry[T]) ReplaceAll(entries []Entry[T], readOnly map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = nil
	r.byName = map[string]entry[T]{}
	r.readOnly = map[string]bool{}
	for _, item := range entries {
		r.registerLocked(entry[T]{value: item.Value, owner: item.Owner})
	}
	for name, allowed := range readOnly {
		if allowed {
			r.readOnly[name] = true
		} else {
			delete(r.readOnly, name)
		}
	}
	r.rebuildSchemasLocked()
}

// Register adds or replaces values with an empty owner. Re-registration keeps
// the original position, so callers see a stable tool order.
func (r *Registry[T]) Register(values ...T) {
	r.registerOwned("", values...)
}

// RegisterOwned adds or replaces values with owner. It is used when cloning
// a registry. Runtime callers normally use Register or ReplaceOwned.
func (r *Registry[T]) RegisterOwned(owner string, values ...T) {
	r.registerOwned(owner, values...)
}

func (r *Registry[T]) registerOwned(owner string, values ...T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, value := range values {
		r.registerLocked(entry[T]{value: value, owner: owner})
	}
	r.rebuildSchemasLocked()
}

// ReplaceOwned atomically replaces all values owned by owner. A value cannot
// take a name owned by a different provider. The returned names were skipped.
func (r *Registry[T]) ReplaceOwned(owner string, values []T, readOnly map[string]bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeOwnedLocked(owner)
	var skipped []string
	for _, value := range values {
		name := r.nameOf(value)
		if current, exists := r.byName[name]; exists && current.owner != owner {
			skipped = append(skipped, name)
			continue
		}
		r.registerLocked(entry[T]{value: value, owner: owner})
		if readOnly[name] {
			r.readOnly[name] = true
		} else {
			delete(r.readOnly, name)
		}
	}
	r.rebuildSchemasLocked()
	return skipped
}

// UnregisterOwned removes all values for owner, or only the named values when
// names is non-empty. A name reused by another owner must survive cleanup.
func (r *Registry[T]) UnregisterOwned(owner string, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(names) == 0 {
		r.removeOwnedLocked(owner)
	} else {
		drop := make(map[string]bool, len(names))
		for _, name := range names {
			drop[name] = true
		}
		kept := r.entries[:0]
		for _, current := range r.entries {
			name := r.nameOf(current.value)
			if current.owner == owner && drop[name] {
				r.deleteOwnedIndexLocked(owner, name)
				continue
			}
			kept = append(kept, current)
		}
		r.entries = kept
	}
	r.rebuildSchemasLocked()
}

// Remove deletes names regardless of owner. It is for compatibility and test
// paths, not provider cleanup.
func (r *Registry[T]) Remove(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
		delete(r.byName, name)
		delete(r.readOnly, name)
	}
	kept := r.entries[:0]
	for _, current := range r.entries {
		if !drop[r.nameOf(current.value)] {
			kept = append(kept, current)
		}
	}
	r.entries = kept
	r.rebuildSchemasLocked()
}

// Lookup returns the current value for name.
func (r *Registry[T]) Lookup(name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	current, ok := r.byName[name]
	return current.value, ok
}

// CanClaim reports whether owner may register name without replacing a value
// owned by a different provider.
func (r *Registry[T]) CanClaim(owner, name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	current, ok := r.byName[name]
	return !ok || current.owner == owner
}

// Snapshot returns the values in registration order.
func (r *Registry[T]) Snapshot() []T {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]T, len(r.entries))
	for i, current := range r.entries {
		out[i] = current.value
	}
	return out
}

// Entries returns values and owners in registration order.
func (r *Registry[T]) Entries() []Entry[T] {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.entriesLocked()
}

// SnapshotState returns values, owners, and read-only classifications from
// one consistent point in time. Use ReplaceAll to restore the snapshot.
func (r *Registry[T]) SnapshotState() ([]Entry[T], map[string]bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.entriesLocked(), r.readOnlySnapshotLocked()
}

func (r *Registry[T]) entriesLocked() []Entry[T] {
	out := make([]Entry[T], len(r.entries))
	for i, current := range r.entries {
		out[i] = Entry[T]{Value: current.value, Owner: current.owner}
	}
	return out
}

// Schemas returns the model-facing definitions in registration order.
func (r *Registry[T]) Schemas() []map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string]any, len(r.entries))
	for i, current := range r.entries {
		out[i] = current.schema
	}
	return out
}

// ReadOnlySchemas returns definitions for values classified as read-only.
func (r *Registry[T]) ReadOnlySchemas() []map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []map[string]any
	for _, current := range r.entries {
		if r.readOnly[r.nameOf(current.value)] {
			out = append(out, current.schema)
		}
	}
	return out
}

// IsReadOnly reports the current classification for name.
func (r *Registry[T]) IsReadOnly(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.readOnly[name]
}

// ReadOnlySnapshot returns the names classified as read-only.
func (r *Registry[T]) ReadOnlySnapshot() map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.readOnlySnapshotLocked()
}

func (r *Registry[T]) readOnlySnapshotLocked() map[string]bool {
	out := make(map[string]bool, len(r.readOnly))
	for name, readOnly := range r.readOnly {
		if readOnly {
			out[name] = true
		}
	}
	return out
}

// SetReadOnly changes the classification for name.
func (r *Registry[T]) SetReadOnly(name string, readOnly bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if readOnly {
		r.readOnly[name] = true
	} else {
		delete(r.readOnly, name)
	}
}

// RebuildSchemas refreshes every cached definition from its current value.
func (r *Registry[T]) RebuildSchemas() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rebuildSchemasLocked()
}

func (r *Registry[T]) registerLocked(next entry[T]) {
	name := r.nameOf(next.value)
	next.schema = r.schemaOf(next.value)
	if _, exists := r.byName[name]; exists {
		for i := range r.entries {
			if r.nameOf(r.entries[i].value) == name {
				r.entries[i] = next
				break
			}
		}
	} else {
		r.entries = append(r.entries, next)
	}
	r.byName[name] = next
}

func (r *Registry[T]) removeOwnedLocked(owner string) {
	kept := r.entries[:0]
	for _, current := range r.entries {
		if current.owner == owner {
			r.deleteOwnedIndexLocked(owner, r.nameOf(current.value))
			continue
		}
		kept = append(kept, current)
	}
	r.entries = kept
}

func (r *Registry[T]) deleteOwnedIndexLocked(owner, name string) {
	current, ok := r.byName[name]
	if !ok || current.owner != owner {
		return
	}
	delete(r.byName, name)
	delete(r.readOnly, name)
}

func (r *Registry[T]) rebuildSchemasLocked() {
	for i := range r.entries {
		r.entries[i].schema = r.schemaOf(r.entries[i].value)
		name := r.nameOf(r.entries[i].value)
		current := r.byName[name]
		current.schema = r.entries[i].schema
		r.byName[name] = current
	}
}
