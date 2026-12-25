package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func resetCheckpointRestoreTestState(t *testing.T) {
	t.Helper()
	oldCPs, oldOff := checkpoints, runtimeCheckpointsOff()
	checkpoints = nil
	setRuntimeCheckpointsOff(false)
	t.Cleanup(func() {
		checkpoints = oldCPs
		setRuntimeCheckpointsOff(oldOff)
	})
}

func writeCheckpointRestoreTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func readCheckpointRestoreTestFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// driveCheckpointRestore drives the real /rewind handler through its two
// prompts, so the tests exercise the production restore path rather than a
// copy of its git commands.
func driveCheckpointRestore(t *testing.T, root string) {
	t.Helper()
	oldLines, oldForceTTY, oldStdinTTY := lines, forceTTY, stdinTTY
	lines = make(chan string, 2)
	lines <- "1"
	lines <- "y"
	forceTTY, stdinTTY = false, false
	defer func() { lines, forceTTY, stdinTTY = oldLines, oldForceTTY, oldStdinTTY }()
	ctrl := NewSessionController("http://example.invalid", "test-model", &Sandbox{Root: root}, &SessionStore{}, nil)
	ctrl.cp.items = append([]checkpoint(nil), checkpoints...)
	ctrl.Rewind(root)
}

func TestCheckpointRestoreRecoversModifiedTrackedFile(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)

	writeCheckpointRestoreTestFile(t, dir, "f.go", "checkpoint state\n")
	takeCheckpoint(dir, "edit before checkpoint")
	if len(checkpoints) != 1 || checkpoints[0].hash == "" {
		t.Fatalf("dirty tree must produce a hash checkpoint: %+v", checkpoints)
	}

	writeCheckpointRestoreTestFile(t, dir, "f.go", "damage after checkpoint\n")
	driveCheckpointRestore(t, dir)

	if got := readCheckpointRestoreTestFile(t, dir, "f.go"); got != "checkpoint state\n" {
		t.Fatalf("restore must recover the tracked file content from the checkpoint, got %q", got)
	}
}

func TestCheckpointRestoreRecoversDeletedTrackedFile(t *testing.T) {
	for _, tc := range []struct {
		name           string
		dirtyAtCapture bool
	}{
		{name: "checkpoint with uncommitted changes", dirtyAtCapture: true},
		{name: "clean checkpoint", dirtyAtCapture: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := initGitRepo(t)
			resetCheckpointRestoreTestState(t)
			writeCheckpointRestoreTestFile(t, dir, "deleted.txt", "restore me\n")
			if out, err := gitRun(dir, "add", "-A"); err != nil {
				t.Fatalf("git add: %v %s", err, out)
			}
			if out, err := gitRun(dir, "commit", "-qm", "chore: add deleted fixture"); err != nil {
				t.Fatalf("git commit: %v %s", err, out)
			}
			if tc.dirtyAtCapture {
				writeCheckpointRestoreTestFile(t, dir, "f.go", "checkpoint state\n")
			}

			takeCheckpoint(dir, "delete after checkpoint")
			if len(checkpoints) != 1 {
				t.Fatalf("checkpoint was not recorded: %+v", checkpoints)
			}
			if tc.dirtyAtCapture && checkpoints[0].hash == "" {
				t.Fatal("dirty tree must produce a hash checkpoint")
			}
			if !tc.dirtyAtCapture && checkpoints[0].hash != "" {
				t.Fatalf("clean tree must produce an empty hash checkpoint: %+v", checkpoints[0])
			}

			if err := os.Remove(filepath.Join(dir, "deleted.txt")); err != nil {
				t.Fatalf("delete tracked file: %v", err)
			}
			driveCheckpointRestore(t, dir)

			if got := readCheckpointRestoreTestFile(t, dir, "deleted.txt"); got != "restore me\n" {
				t.Fatalf("restore must recover a tracked file deleted after the checkpoint, got %q", got)
			}
		})
	}
}

func TestCheckpointRestoreLeavesPostCheckpointUntrackedFile(t *testing.T) {
	dir := initGitRepo(t)
	resetCheckpointRestoreTestState(t)

	writeCheckpointRestoreTestFile(t, dir, "f.go", "checkpoint state\n")
	takeCheckpoint(dir, "create file after checkpoint")
	if len(checkpoints) != 1 || checkpoints[0].hash == "" {
		t.Fatalf("dirty tree must produce a hash checkpoint: %+v", checkpoints)
	}

	writeCheckpointRestoreTestFile(t, dir, "created-after.txt", "untracked, keep me\n")
	writeCheckpointRestoreTestFile(t, dir, "f.go", "damage after checkpoint\n")
	driveCheckpointRestore(t, dir)

	if got := readCheckpointRestoreTestFile(t, dir, "created-after.txt"); got != "untracked, keep me\n" {
		t.Fatalf("restore must leave a file created after the checkpoint in place, got %q", got)
	}
	if got := readCheckpointRestoreTestFile(t, dir, "f.go"); got != "checkpoint state\n" {
		t.Fatalf("restore did not run: tracked file still has post-checkpoint content %q", got)
	}
	status, err := gitRun(dir, "status", "--porcelain")
	if err != nil {
		t.Fatalf("git status: %v %s", err, status)
	}
	if !strings.Contains(status, "?? created-after.txt") {
		t.Fatalf("post-checkpoint file must remain untracked after restore, status:\n%s", status)
	}
}
