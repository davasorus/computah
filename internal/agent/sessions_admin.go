package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SessionInfo is one persisted session with its user-visible metadata.
type SessionInfo struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Messages int    `json:"messages"`
	Latest   bool   `json:"latest"`
}

// ListSessions returns all sessions for workdir, newest first.
func ListSessions(workdir string) ([]SessionInfo, error) {
	st := newSessionStore(workdir)
	defer st.Close()
	if st.Dir() == "" {
		return nil, fmt.Errorf("session persistence unavailable")
	}
	summaries := st.SessionSummaries()
	out := make([]SessionInfo, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, SessionInfo{
			Name:     s.Name,
			Title:    s.Title,
			Messages: s.Messages,
			Latest:   s.Latest,
		})
	}
	return out, nil
}

// ReadSession returns one named session transcript for workdir.
func ReadSession(workdir, name string) ([]Message, error) {
	st := newSessionStore(workdir)
	defer st.Close()
	return st.SessionTranscript(name)
}

// DeleteSession removes one named session and its sidecar files. It refuses
// path traversal and does not touch any other session.
func DeleteSession(workdir, name string) error {
	st := newSessionStore(workdir)
	defer st.Close()
	if st.Dir() == "" {
		return fmt.Errorf("session persistence unavailable")
	}
	name = strings.TrimSpace(strings.TrimSuffix(name, ".jsonl"))
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid session name")
	}
	base := filepath.Join(st.Dir(), name)
	paths := []string{base + ".jsonl", base + ".title", base + ".parent"}
	found := false
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			found = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if !found {
		return fmt.Errorf("session %q not found", name)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
