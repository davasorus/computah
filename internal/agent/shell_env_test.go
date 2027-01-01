package agent

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestParseCapturedEnvironmentIgnoresProfileNoise(t *testing.T) {
	data := "profile banner\n" + shellEnvMarker + "\x00PATH=/usr/bin\x00MULTI=line one\nline two\x00WITH_EQUALS=a=b c\x00"
	env, err := parseCapturedEnvironment([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\x00")
	if !strings.Contains(joined, "PATH=/usr/bin") ||
		!strings.Contains(joined, "MULTI=line one\nline two") ||
		!strings.Contains(joined, "WITH_EQUALS=a=b c") {
		t.Fatalf("captured environment = %q", env)
	}
	if strings.Contains(joined, "profile banner") {
		t.Fatalf("profile output leaked into environment: %q", env)
	}
}

func TestParseCapturedEnvironmentRejectsMissingMarker(t *testing.T) {
	if _, err := parseCapturedEnvironment([]byte("PATH=/usr/bin\x00")); err == nil {
		t.Fatal("missing marker was accepted")
	}
}

func TestMergeShellEnvironmentKeepsProcessOnlyValues(t *testing.T) {
	captured := []string{"PATH=/login/bin", "HOME=/home/user"}
	current := []string{"PATH=/process/bin", "COMPUTAH_SAFE_SETTING=keep"}
	got := mergeShellEnvironment(captured, current)
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "PATH=/login/bin") || strings.Contains(joined, "PATH=/process/bin") {
		t.Fatalf("login PATH did not win: %q", got)
	}
	if !strings.Contains(joined, "COMPUTAH_SAFE_SETTING=keep") {
		t.Fatalf("process-only value was lost: %q", got)
	}
}

func TestCommandEnvironmentScrubsSecretsInBothModes(t *testing.T) {
	t.Setenv("COMPUTAH_API_KEY", "api-secret")
	t.Setenv("COMPUTAH_DASH_TOKEN", "dash-secret")
	t.Setenv("COMPUTAH_SAFE_SETTING", "keep")
	resetShellEnvironmentForTest()
	t.Cleanup(resetShellEnvironmentForTest)

	for _, mode := range []string{ShellEnvInherit, ShellEnvLogin} {
		rt := NewRuntime()
		rt.SetShellEnv(mode)
		env := strings.Join(commandEnvironmentFor(rt), "\n")
		if strings.Contains(env, "COMPUTAH_API_KEY=") || strings.Contains(env, "COMPUTAH_DASH_TOKEN=") {
			t.Fatalf("%s environment contains a Computah secret", mode)
		}
		if !strings.Contains(env, "COMPUTAH_SAFE_SETTING=keep") {
			t.Fatalf("%s environment lost an unrelated value", mode)
		}
	}
}

func TestCommandEnvironmentCaptureRunsOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell profiles")
	}
	resetShellEnvironmentForTest()
	t.Cleanup(resetShellEnvironmentForTest)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	profile := "counter=" + filepath.Join(home, "count") + "\n" +
		"n=0; [ ! -f \"$counter\" ] || n=$(cat \"$counter\")\n" +
		"echo $((n+1)) > \"$counter\"\n" +
		"export COMPUTAH_PROFILE_VALUE=ok\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime()
	rt.SetShellEnv(ShellEnvLogin)
	for i := 0; i < 5; i++ {
		env := strings.Join(commandEnvironmentFor(rt), "\n")
		if !strings.Contains(env, "COMPUTAH_PROFILE_VALUE=ok") {
			t.Fatalf("capture %d missed profile value", i)
		}
	}
	data, err := os.ReadFile(filepath.Join(home, "count"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != "1" {
		t.Fatalf("login profile ran %s times, want 1", data)
	}
}

func TestCommandEnvironmentCaptureConcurrent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell profiles")
	}
	resetShellEnvironmentForTest()
	t.Cleanup(resetShellEnvironmentForTest)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	profile := "sleep 0.1\nexport COMPUTAH_PROFILE_VALUE=ok\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime()
	rt.SetShellEnv(ShellEnvLogin)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if env := strings.Join(commandEnvironmentFor(rt), "\n"); !strings.Contains(env, "COMPUTAH_PROFILE_VALUE=ok") {
				t.Error("concurrent capture missed profile value")
			}
		}()
	}
	wg.Wait()
}

func TestExecShellUsesCapturedEnvironmentWithoutLoginPerCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell profiles")
	}
	resetShellEnvironmentForTest()
	t.Cleanup(resetShellEnvironmentForTest)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	profile := "export COMPUTAH_PROFILE_VALUE=from-profile\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err := ExecShellContext(withSessionContext(t.Context(), NewRuntime(), nil),
		`printf '%s' "$COMPUTAH_PROFILE_VALUE"`, t.TempDir(), false)
	if err != nil || code != 0 {
		t.Fatalf("ExecShellContext code=%d err=%v out=%q", code, err, out)
	}
	if out != "from-profile" {
		t.Fatalf("output = %q, want profile value", out)
	}
}

func TestBoundedBufferKeepsTail(t *testing.T) {
	var b boundedBuffer
	b.limit = 4
	_, _ = io.Copy(&b, strings.NewReader("abcdefgh"))
	if got := string(b.Bytes()); got != "efgh" {
		t.Fatalf("bounded buffer = %q, want efgh", got)
	}
}
