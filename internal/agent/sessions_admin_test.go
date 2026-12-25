package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionAdminListReadDelete(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	st := newSessionStore(root)
	st.Append([]Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "first prompt"}})
	name := strings.TrimSuffix(filepath.Base(st.Path()), ".jsonl")
	st.Close()

	sessions, err := ListSessions(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Name != name || sessions[0].Title != "first prompt" {
		t.Fatalf("sessions = %+v", sessions)
	}
	messages, err := ReadSession(root, name)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Content != "first prompt" {
		t.Fatalf("messages = %+v", messages)
	}
	if err := DeleteSession(root, name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir(), name+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("session file remains: %v", err)
	}
	if err := DeleteSession(root, name); err == nil {
		t.Fatal("deleting a missing session must fail")
	}
}

func TestSessionAdminRejectsTraversal(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	for _, name := range []string{"", "../x", "a/b", `a\b`, "..", ".hidden"} {
		if err := DeleteSession(root, name); err == nil {
			t.Fatalf("DeleteSession(%q) succeeded", name)
		}
	}
	if _, err := ReadSession(root, "../secret"); err == nil {
		t.Fatal("ReadSession traversal succeeded")
	}
}

func TestSessionAdminRemovesSidecars(t *testing.T) {
	setTestHome(t, t.TempDir())
	root := t.TempDir()
	st := newSessionStore(root)
	st.Append([]Message{{Role: "user", Content: "hello"}})
	name := strings.TrimSuffix(filepath.Base(st.Path()), ".jsonl")
	base := filepath.Join(st.Dir(), name)
	if err := os.WriteFile(base+".title", []byte("title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".parent", []byte("parent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := DeleteSession(root, name); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".jsonl", ".title", ".parent"} {
		if _, err := os.Stat(base + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s remains: %v", suffix, err)
		}
	}
}
