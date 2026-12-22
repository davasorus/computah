package agent

import "testing"

// setTestHome points the platform home-directory lookup at a temporary
// directory. Windows os.UserHomeDir reads USERPROFILE, while Unix reads HOME.
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

// newTestSessionStore closes the transcript before Windows removes t.TempDir.
func newTestSessionStore(t *testing.T, workdir string) *SessionStore {
	t.Helper()
	st := newSessionStore(workdir)
	t.Cleanup(st.Close)
	return st
}
