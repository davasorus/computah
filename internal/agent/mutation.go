package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/davasorus/computah/internal/diff"
)

// SandboxMutation describes one complete file version in a mutation
// transaction. Data is the content to write and Existed reports whether the
// path was present before the mutation. Mode is the target permission mode.
type SandboxMutation struct {
	Path    string
	Data    []byte
	Mode    os.FileMode
	Existed bool
}

// mutationWrite is a narrow test seam. Production always writes complete
// temporary files and atomically renames them.
var mutationWrite = writeAtomicMode

// mutationState serializes access to the session mutation ledger. Tool calls
// can arrive from the dashboard, model, and verify loop concurrently.
type mutationState struct {
	mu    sync.RWMutex
	paths []string
	set   map[string]bool
	seq   int // successful mutation batches, including repeats on one file
}

func (m *mutationState) initLocked() {
	if m.set == nil {
		m.set = make(map[string]bool, len(m.paths))
		for _, p := range m.paths {
			m.set[p] = true
		}
	}
}

func (m *mutationState) record(paths ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initLocked()
	m.seq++
	for _, p := range paths {
		if p == "" || m.set[p] {
			continue
		}
		m.set[p] = true
		m.paths = append(m.paths, p)
	}
}

func (m *mutationState) contains(path string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.set != nil {
		return m.set[path]
	}
	for _, p := range m.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (m *mutationState) count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.paths)
}

func (m *mutationState) snapshot() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, len(m.paths))
	copy(out, m.paths)
	return out
}

// ModifiedCount returns the number of distinct files changed this session.
func (s *Sandbox) ModifiedCount() int {
	return s.modified.count()
}

// MutationSeq increases on every successful write. Use it, not ModifiedCount,
// to answer "did this turn change files?".
func (s *Sandbox) MutationSeq() int {
	s.modified.mu.RLock()
	defer s.modified.mu.RUnlock()
	return s.modified.seq
}

// ModifiedFile reports whether path was changed by this session's mutation
// ledger. It accepts the canonical or original path form.
func (s *Sandbox) ModifiedFile(path string) bool {
	abs, err := s.resolve(path)
	if err == nil && s.modified.contains(abs) {
		return true
	}
	return s.modified.contains(path)
}

// ModifiedFiles returns a stable snapshot of canonical paths changed during
// this session.
func (s *Sandbox) ModifiedFiles() []string {
	return s.modified.snapshot()
}

// RecordMutation adds paths to the session mutation ledger. Callers should
// pass the path returned by ValidateMutationPath where possible.
func (s *Sandbox) RecordMutation(paths ...string) {
	canonical := make([]string, 0, len(paths))
	for _, p := range paths {
		// Preserve the caller's slash form for display/tests, but resolve
		// aliases to the same absolute canonical path where possible.
		if !filepath.IsAbs(p) {
			p = filepath.ToSlash(p)
		} else {
			abs, err := s.resolve(p)
			if err != nil {
				abs, err = filepath.Abs(p)
				if err != nil {
					abs = filepath.Clean(p)
				}
			}
			p = abs
		}
		canonical = append(canonical, p)
	}
	s.modified.record(canonical...)
}

// ValidateMutationPath resolves a model-supplied path, rejects protected
// names and non-regular/symlink targets, and returns the canonical target
// path and its current permission mode.
func (s *Sandbox) ValidateMutationPath(path string) (string, os.FileMode, error) {
	if isProtected(path) {
		return "", 0, fmt.Errorf("%s matches a protected pattern", path)
	}
	abs, err := s.resolve(path)
	if err != nil {
		return "", 0, err
	}
	return validateRegularMutationTarget(abs)
}

// canonicalMutationTarget is the path-safe form used by multi-file tools.
// It resolves aliases and symlinks to the same canonical key before the
// regular-file check. Existing targets must be regular; new targets are
// validated through their resolved parent.
func (s *Sandbox) canonicalMutationTarget(path string) (string, os.FileMode, error) {
	if isProtected(path) {
		return "", 0, fmt.Errorf("%s matches a protected pattern", path)
	}
	abs, err := s.resolve(path)
	if err != nil {
		return "", 0, err
	}
	if info, err := os.Lstat(abs); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", 0, fmt.Errorf("refusing to modify symlink %s", abs)
		}
		if !info.Mode().IsRegular() {
			return "", 0, fmt.Errorf("refusing to modify non-regular file %s", abs)
		}
		return abs, info.Mode().Perm(), nil
	}
	return abs, 0o644, nil
}

func validateRegularMutationTarget(path string) (string, os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return path, 0o644, nil
		}
		return "", 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", 0, fmt.Errorf("refusing to modify symlink %s", path)
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("refusing to modify non-regular file %s", path)
	}
	return path, info.Mode().Perm(), nil
}

// writeAtomicMode writes data to path atomically, preserves mode, and never
// follows a symlink at the target. The temporary file lives in the target
// directory so the final rename is atomic.
func writeAtomicMode(path string, data []byte, mode os.FileMode) error {
	if _, _, err := validateRegularMutationTarget(path); err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agent-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// writeAtomic keeps the historical helper signature.
func writeAtomic(path string, data []byte) error {
	return writeAtomicMode(path, data, 0)
}

func (s *Sandbox) backupCanonical(path string) (bool, error) {
	abs, mode, err := s.canonicalMutationTarget(path)
	if err != nil {
		return false, err
	}
	old, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if s.modified.contains(abs) {
		return true, nil
	}
	idx, err := s.backupStoreForSession()
	if err != nil {
		return true, err
	}
	if _, err := idx.Record(abs, old, mode); err != nil {
		return true, fmt.Errorf("could not create backup: %w", err)
	}
	return true, nil
}

// prepareMutation validates every target before any write occurs and captures
// the exact pre-write bytes for rollback.
func (s *Sandbox) prepareMutation(paths []string) ([]SandboxMutation, error) {
	out := make([]SandboxMutation, 0, len(paths))
	seen := map[string]bool{}
	for _, raw := range paths {
		abs, mode, err := s.canonicalMutationTarget(raw)
		if err != nil {
			return nil, err
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		data, err := os.ReadFile(abs)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if !exists {
			data = nil
		}
		out = append(out, SandboxMutation{Path: abs, Data: data, Mode: mode, Existed: exists})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// prepareMutationWrites validates the caller's complete destination list and
// binds each new content to the captured pre-write state. No destination is
// written until every target has passed validation.
func (s *Sandbox) prepareMutationWrites(mutations []SandboxMutation) ([]SandboxMutation, error) {
	paths := make([]string, 0, len(mutations))
	byPath := make(map[string]SandboxMutation, len(mutations))
	for _, m := range mutations {
		abs, _, err := s.canonicalMutationTarget(m.Path)
		if err != nil {
			return nil, err
		}
		if _, exists := byPath[abs]; exists {
			return nil, fmt.Errorf("duplicate mutation target %s", abs)
		}
		m.Path = abs
		byPath[abs] = m
		paths = append(paths, abs)
	}
	originals, err := s.prepareMutation(paths)
	if err != nil {
		return nil, err
	}
	out := make([]SandboxMutation, 0, len(mutations))
	for _, original := range originals {
		m := byPath[original.Path]
		m.Mode = original.Mode
		m.Existed = original.Existed
		out = append(out, m)
	}
	return out, nil
}

// ApplyMutations writes a complete set of files as one logical transaction.
// If any write fails, already-applied files are restored to their captured
// pre-write bytes. A rollback failure is returned explicitly for manual
// recovery.
func (s *Sandbox) ApplyMutations(mutations []SandboxMutation) error {
	return s.applyMutations(mutations)
}

func (s *Sandbox) applyMutations(mutations []SandboxMutation) error {
	if len(mutations) == 0 {
		return nil
	}
	prepared, err := s.prepareMutationWrites(mutations)
	if err != nil {
		return err
	}
	// Recreate the originals from the same validated targets. The input slice
	// is never modified, and rollback uses these pre-write bytes rather than
	// the new content.
	originals := make([]SandboxMutation, len(prepared))
	for i, m := range prepared {
		data, readErr := os.ReadFile(m.Path)
		exists := readErr == nil
		if readErr != nil && !os.IsNotExist(readErr) {
			return readErr
		}
		if !exists {
			data = nil
		}
		originals[i] = SandboxMutation{
			Path:    m.Path,
			Data:    data,
			Mode:    m.Mode,
			Existed: exists,
		}
	}

	// All validation and backup work precedes the first write.
	for _, m := range prepared {
		if _, err := s.backup(m.Path); err != nil {
			return err
		}
	}

	applied := make([]SandboxMutation, 0, len(prepared))
	for i, m := range prepared {
		if err := s.mutationWriter()(m.Path, m.Data, m.Mode); err != nil {
			rollbackErr := s.rollbackMutations(applied)
			if rollbackErr != nil {
				return fmt.Errorf("write %s failed: %w; rollback incomplete: %v", m.Path, err, rollbackErr)
			}
			return fmt.Errorf("write %s failed: %w (all prior writes rolled back)", m.Path, err)
		}
		// Roll back to the bytes captured before this transaction, not the
		// new content that was just written.
		applied = append(applied, originals[i])
	}

	paths := make([]string, 0, len(prepared))
	for _, m := range prepared {
		paths = append(paths, m.Path)
	}
	s.modified.record(paths...)
	return nil
}

func (s *Sandbox) rollbackMutations(originals []SandboxMutation) error {
	var errs []error
	for i := len(originals) - 1; i >= 0; i-- {
		m := originals[i]
		if !m.Existed {
			if err := os.Remove(m.Path); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("%s: %w", m.Path, err))
			}
			continue
		}
		if err := s.mutationWriter()(m.Path, m.Data, m.Mode); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m.Path, err))
		}
	}
	return errors.Join(errs...)
}

// RestoreFromBackup restores path from this session's external backup. A file
// created by this session has no backup; restoring it means removing it.
func (s *Sandbox) RestoreFromBackup(path string) error {
	abs, mode, err := s.canonicalMutationTarget(path)
	if err != nil {
		return err
	}
	if !s.modified.contains(abs) {
		return fmt.Errorf("no backup for %s in this session", path)
	}
	idx, err := s.backupStoreForSession()
	if err != nil {
		return err
	}
	data, backupMode, existed, err := idx.Lookup(abs)
	if err != nil {
		return err
	}
	if !existed {
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return err
		}
		s.modified.record(abs)
		return nil
	}
	if mode == 0 {
		mode = backupMode
	}
	if err := writeAtomicMode(abs, data, mode); err != nil {
		return err
	}
	s.modified.record(abs)
	return nil
}

// BackupData returns the pre-session bytes for path. The boolean is false
// when the file did not exist at the start of this session.
func (s *Sandbox) BackupData(path string) ([]byte, os.FileMode, bool, error) {
	abs, err := s.resolve(path)
	if err != nil {
		return nil, 0, false, err
	}
	idx, err := s.backupStoreForSession()
	if err != nil {
		return nil, 0, false, err
	}
	return idx.Lookup(abs)
}

// ApplyUnifiedDiff applies the text/unified-diff subset emitted by
// `gopls rename -d`. It validates every destination before writing, handles
// multiple files and hunks, preserves modes, and commits through the same
// rollback transaction as edit_files. Paths are confined to the sandbox.
func (s *Sandbox) ApplyUnifiedDiff(patch []byte) ([]string, error) {
	files, err := diff.ParsePatch(patch)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("gopls produced an empty diff")
	}

	mutations := make([]SandboxMutation, 0, len(files))
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if f.NewPath == "" {
			return nil, fmt.Errorf("gopls diff has no destination path")
		}
		if strings.HasPrefix(f.NewPath, "/dev/null") {
			return nil, fmt.Errorf("refusing to apply deletion diff for %s", f.OldPath)
		}
		abs, mode, err := s.canonicalMutationTarget(f.NewPath)
		if err != nil {
			return nil, err
		}
		original, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("read %s before applying gopls diff: %w", f.NewPath, err)
		}
		updated, err := diff.ApplyPatchHunks(string(original), f.Hunks)
		if err != nil {
			return nil, fmt.Errorf("apply gopls diff to %s: %w", f.NewPath, err)
		}
		mutations = append(mutations, SandboxMutation{Path: abs, Data: []byte(updated), Mode: mode, Existed: true})
		paths = append(paths, abs)
	}
	// ApplyMutations revalidates the complete target set and captures the
	// pre-write bytes before the first write.
	if err := s.ApplyMutations(mutations); err != nil {
		return nil, err
	}
	return paths, nil
}

// NewFileMutation builds a transaction entry with default file mode.
func NewFileMutation(path string, data []byte) SandboxMutation {
	return SandboxMutation{Path: path, Data: data, Mode: 0o644}
}
