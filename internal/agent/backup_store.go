// Session file backups live outside the repository. They are keyed by the
// canonical workspace, the session, and the canonical file path. An index in
// each session directory maps a path hash to its original bytes.
package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type backupEntry struct {
	Path      string    `json:"path"`
	Backup    string    `json:"backup"`
	Mode      uint32    `json:"mode"`
	CreatedAt time.Time `json:"created_at"`
}

type backupIndex struct {
	mu      sync.Mutex
	dir     string
	entries map[string]backupEntry
}

var backupStores struct {
	sync.Mutex
	byKey map[string]*backupIndex
}

// newBackupSessionID returns a random directory name. A timestamp alone can
// collide when two sessions start in one second.
func newBackupSessionID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "fallback-" + time.Now().UTC().Format("20060102-150405.000000000")
	}
	return hex.EncodeToString(id[:])
}

// backupStoreFor returns the index for one workspace and session. Both values
// are hashed before they become path components.
func backupStoreFor(root, session string) (*backupIndex, error) {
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
	key := filepath.Join(home, ".agent", "backups",
		hex.EncodeToString(workspace[:8]), hex.EncodeToString(sessionSum[:8]))

	backupStores.Lock()
	defer backupStores.Unlock()
	if backupStores.byKey == nil {
		backupStores.byKey = map[string]*backupIndex{}
	}
	if idx := backupStores.byKey[key]; idx != nil {
		return idx, nil
	}
	idx := &backupIndex{dir: key, entries: map[string]backupEntry{}}
	if data, err := os.ReadFile(filepath.Join(key, "index.json")); err == nil {
		var entries []backupEntry
		if json.Unmarshal(data, &entries) == nil {
			for _, entry := range entries {
				idx.entries[entry.Path] = entry
			}
		}
	}
	backupStores.byKey[key] = idx
	return idx, nil
}

func (idx *backupIndex) backupPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(idx.dir, hex.EncodeToString(sum[:])+".bak")
}

func (idx *backupIndex) saveLocked() error {
	entries := make([]backupEntry, 0, len(idx.entries))
	for _, entry := range idx.entries {
		entries = append(entries, entry)
	}
	if err := os.MkdirAll(idx.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicMode(filepath.Join(idx.dir, "index.json"), append(data, '\n'), 0o600)
}

// store records path's pre-session bytes once. Later writes to the same path
// keep the original backup, matching the historical .bak semantics.
func (idx *backupIndex) store(path string, data []byte, mode os.FileMode) (string, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if entry, ok := idx.entries[path]; ok {
		return entry.Backup, nil
	}
	backup := idx.backupPath(path)
	if err := os.MkdirAll(idx.dir, 0o700); err != nil {
		return "", err
	}
	if err := writeAtomicMode(backup, data, mode); err != nil {
		return "", err
	}
	idx.entries[path] = backupEntry{
		Path:      path,
		Backup:    backup,
		Mode:      uint32(mode.Perm()),
		CreatedAt: time.Now().UTC(),
	}
	if err := idx.saveLocked(); err != nil {
		return "", err
	}
	return backup, nil
}

// pathFor returns the external backup path for path.
func (idx *backupIndex) pathFor(path string) (string, bool) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	entry, ok := idx.entries[path]
	return entry.Backup, ok
}

// lookup returns the pre-session bytes for path. If no backup was recorded,
// the file was new when this session first wrote it.
func (idx *backupIndex) lookup(path string) ([]byte, os.FileMode, bool, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	entry, ok := idx.entries[path]
	if !ok {
		return nil, 0, false, nil
	}
	data, err := os.ReadFile(entry.Backup)
	if err != nil {
		return nil, 0, true, err
	}
	return data, os.FileMode(entry.Mode), true, nil
}

// displayPath shortens a backup path for terminal messages.
func (idx *backupIndex) displayPath(path string) string {
	return "~/.agent/backups/" + filepath.Base(filepath.Dir(idx.dir)) + "/" +
		filepath.Base(idx.dir) + "/" + filepath.Base(path)
}
