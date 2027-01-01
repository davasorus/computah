// Package backup stores pre-session file content outside the repository.
//
// A Store belongs to one workspace and session. The first Record call for a
// path keeps the supplied bytes and mode. Later calls for the same path keep
// the original backup. The package owns its index cache and concurrency
// controls; callers supply the workspace root and session ID.
package backup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// StoreEntry is one indexed pre-session backup.
type StoreEntry struct {
	Path      string    `json:"path"`
	Backup    string    `json:"backup"`
	Mode      uint32    `json:"mode"`
	CreatedAt time.Time `json:"created_at"`
}

type entry = StoreEntry

// Store is a session-scoped backup index for one workspace.
type Store struct {
	mu      sync.Mutex
	dir     string
	entries map[string]entry
}

var stores struct {
	sync.Mutex
	byKey map[string]*Store
}

// NewSessionID returns a random directory name for a new backup namespace.
// A timestamp alone can collide when two sessions start in one second.
func NewSessionID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "fallback-" + time.Now().UTC().Format("20060102-150405.000000000")
	}
	return hex.EncodeToString(id[:])
}

// For returns the shared store for root and session. Both values are hashed
// before they become path components.
func For(root, session string) (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	canonical := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		canonical = resolved
	}
	if abs, err := filepath.Abs(canonical); err == nil {
		canonical = abs
	}
	workspace := sha256.Sum256([]byte(canonical))
	sessionSum := sha256.Sum256([]byte(session))
	dir := filepath.Join(home, ".agent", "backups",
		hex.EncodeToString(workspace[:8]), hex.EncodeToString(sessionSum[:8]))

	stores.Lock()
	defer stores.Unlock()
	if stores.byKey == nil {
		stores.byKey = map[string]*Store{}
	}
	if store := stores.byKey[dir]; store != nil {
		return store, nil
	}
	store := &Store{dir: dir, entries: map[string]entry{}}
	if data, err := os.ReadFile(filepath.Join(dir, "index.json")); err == nil {
		var entries []entry
		if json.Unmarshal(data, &entries) == nil {
			for _, item := range entries {
				store.entries[item.Path] = item
			}
		}
	}
	stores.byKey[dir] = store
	return store, nil
}

// Dir returns the directory that holds the index and backup files.
func (s *Store) Dir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dir
}

func (s *Store) backupPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".bak")
}

func (s *Store) saveLocked() error {
	entries := make([]entry, 0, len(s.entries))
	for _, item := range s.entries {
		entries = append(entries, item)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, "index.json"), append(data, '\n'), 0o600)
}

// Record preserves path's pre-session bytes once. Later calls for the same
// path keep the original backup, matching the historical .bak semantics.
func (s *Store) Record(path string, data []byte, mode os.FileMode) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if item, ok := s.entries[path]; ok {
		return item.Backup, nil
	}
	backup := s.backupPath(path)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(backup, data, mode); err != nil {
		return "", err
	}
	s.entries[path] = entry{
		Path:      path,
		Backup:    backup,
		Mode:      uint32(mode.Perm()),
		CreatedAt: time.Now().UTC(),
	}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return backup, nil
}

// PathFor returns the external backup path for path.
func (s *Store) PathFor(path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.entries[path]
	return item.Backup, ok
}

// Lookup returns the pre-session bytes for path. If no backup was recorded,
// the file was new when this session first wrote it.
func (s *Store) Lookup(path string) ([]byte, os.FileMode, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.entries[path]
	if !ok {
		return nil, 0, false, nil
	}
	data, err := os.ReadFile(item.Backup)
	if err != nil {
		return nil, 0, true, err
	}
	return data, os.FileMode(item.Mode), true, nil
}

// DisplayPath shortens a backup path for terminal messages.
func (s *Store) DisplayPath(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return "~/.agent/backups/" + filepath.Base(filepath.Dir(s.dir)) + "/" +
		filepath.Base(s.dir) + "/" + filepath.Base(path)
}

// writeAtomic writes data to a regular file and never follows a symlink at the
// target. The temporary file lives in the target directory so the final
// rename is atomic. Backup directories are private to the current user.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to modify symlink %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to modify non-regular file %s", path)
		}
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
