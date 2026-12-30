// Package gitx owns Git command execution and read-only command parsing.
// It has no dependency on the agent runtime or session state.
package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/policy"
)

// emptyGitTree is the object ID of the empty tree. It exists in every Git
// object database, so it is a safe GIT_ATTR_SOURCE for read-only commands:
// repository .gitattributes files are not consulted at all.
const emptyGitTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Result is a completed Git read. Callers must check OK before using the
// output; a non-zero exit is normal Git behavior, not a Go error.
type Result struct {
	Output   string
	ExitCode int
	Err      error
}

// OK reports whether Git ran and exited successfully.
func (r Result) OK() bool { return r.Err == nil && r.ExitCode == 0 }

// ReadResult runs a Git read command with repository-supplied executable
// helpers disabled. It is intended for commands that are presented to the
// user as read-only (status, diff, log, show, ls-files, blame, stash list).
//
// A normal Git invocation is not side-effect-free. Repository config can set
// core.fsmonitor, diff.external, diff.<driver>.command/textconv, and
// filter.<driver>.clean/smudge/process; attributes select the driver. Any of
// those settings executes a command during a "read" such as git diff.
//
// The defenses here are deliberately layered:
//   - isolate system and global config, and ignore inherited GIT_* config;
//   - point attributes at the empty tree (with system attributes disabled);
//   - disable fsmonitor, pager, signature verification, and hooks;
//   - use Git's --no-ext-diff and --no-textconv options;
//   - enumerate configured filter/diff drivers and make their commands no-ops.
//
// Callers must still pass direct argv (never a shell). The caller supplies
// the operation context and its deadline.
func ReadResult(ctx context.Context, dir string, args ...string) Result {
	if ctx == nil {
		ctx = context.Background()
	}

	env := sanitizedGitEnv()
	full := append(gitReadGlobalArgs(), gitReadOverrides(ctx, dir, env)...)
	filters, diffs := attributeDriverNames(dir)
	for _, name := range filters {
		full = append(full,
			"-c", "filter."+name+".clean=",
			"-c", "filter."+name+".smudge=",
			"-c", "filter."+name+".process=",
			"-c", "filter."+name+".required=false")
	}
	for _, name := range diffs {
		full = append(full,
			"-c", "diff."+name+".command=true",
			"-c", "diff."+name+".textconv=cat")
	}
	full = append(full, gitReadSubcommandArgs(args)...)

	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = dir
	cmd.Env = env
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	// Git reads can produce unbounded patches. Retain a bounded tail instead
	// of buffering the whole object before the tool result is truncated.
	buf := newTailBuffer(100 * 1024)
	cmd.Stdout, cmd.Stderr = buf, buf
	err := cmd.Run()
	out := buf.String()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return Result{Output: out, ExitCode: -1, Err: context.DeadlineExceeded}
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return Result{Output: out, ExitCode: ee.ExitCode()}
		}
		return Result{Output: out, ExitCode: -1, Err: err}
	}
	return Result{Output: out}
}

// Read runs a Git read and returns its output, exit code, and process error.
// Prefer ReadResult so the exit code is checked.
func Read(ctx context.Context, dir string, args ...string) (string, int, error) {
	r := ReadResult(ctx, dir, args...)
	return r.Output, r.ExitCode, r.Err
}

// Run executes a normal Git command with the user's configuration. It is for
// checkpoint and commit operations that intentionally write the object
// database. Callers must provide the appropriate context deadline.
func Run(ctx context.Context, dir string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// InRepo reports whether dir is inside a Git work tree.
func InRepo(ctx context.Context, dir string) bool {
	r := ReadResult(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return r.OK() && strings.TrimSpace(r.Output) == "true"
}

// sanitizedGitEnv keeps the user's normal process environment (PATH, HOME,
// locale, terminal settings) but removes Git control variables. Inherited
// GIT_EXTERNAL_DIFF, GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT, GIT_DIR, and
// similar variables must not redirect or re-enable executable helpers.
func sanitizedGitEnv() []string {
	env := make([]string, 0, len(os.Environ())+12)
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(key, '='); i >= 0 {
			key = key[:i]
		}
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GIT_") || upper == "PAGER" ||
			upper == "EDITOR" || upper == "VISUAL" || upper == "SSH_ASKPASS" ||
			upper == "BASH_ENV" || upper == "ENV" {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_ATTR_SOURCE="+emptyGitTree,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat",
		"PAGER=cat",
	)
}

func gitReadGlobalArgs() []string {
	return []string{
		"--no-optional-locks",
		"--no-pager",
		"-c", "core.fsmonitor=",
		"-c", "core.untrackedCache=false",
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.attributesFile=" + os.DevNull,
		"-c", "core.pager=cat",
		"-c", "pager.diff=cat",
		"-c", "pager.log=cat",
		"-c", "pager.show=cat",
		"-c", "pager.blame=cat",
		"-c", "pager.status=cat",
		"-c", "diff.external=true",
		"-c", "log.showSignature=false",
		"-c", "gpg.program=true",
		"-c", "gpg.ssh.program=true",
		"-c", "gpg.ssh.defaultKeyCommand=",
	}
}

// gitReadSubcommandArgs adds safe defaults to the subcommands that can invoke
// diff helpers. --no-ext-diff and --no-textconv belong after the subcommand.
func gitReadSubcommandArgs(args []string) []string {
	out := append([]string(nil), args...)
	if len(out) == 0 {
		return out
	}
	switch out[0] {
	case "diff", "log", "show":
		out = append(out[:1], append([]string{"--no-ext-diff", "--no-textconv", "--no-show-signature"}, out[1:]...)...)
	case "stash":
		if len(out) > 1 && out[1] == "list" {
			out = append(out[:2], append([]string{"--no-ext-diff", "--no-textconv", "--no-show-signature"}, out[2:]...)...)
		}
	}
	return out
}

// gitReadOverrides makes configured filter and diff drivers inert. The
// isolated config is read first; this cannot execute helper commands. Driver
// names are arbitrary, so every configured name must be overridden.
func gitReadOverrides(ctx context.Context, dir string, env []string) []string {
	var overrides []string
	seen := map[string]bool{}
	add := func(key, value string) {
		if seen[key] {
			return
		}
		seen[key] = true
		overrides = append(overrides, "-c", key+"="+value)
	}
	for _, key := range gitConfiguredKeys(ctx, dir, env) {
		parts := strings.SplitN(key, ".", 3)
		if len(parts) != 3 {
			continue
		}
		switch strings.ToLower(parts[0]) {
		case "filter":
			switch strings.ToLower(parts[2]) {
			case "clean", "smudge", "process":
				add(key, "")
			case "required":
				add(key, "false")
			}
		case "diff":
			switch strings.ToLower(parts[2]) {
			case "command":
				add(key, "true")
			case "textconv":
				add(key, "cat")
			}
		}
	}
	return overrides
}

// gitConfiguredKeys reads isolated config. Attribute-selected driver names
// need not appear in config, so the caller must also append driver names from
// the repository's attribute files.
func gitConfiguredKeys(ctx context.Context, dir string, env []string) []string {
	args := append(gitReadGlobalArgs(), "config", "--get-regexp", `^(filter|diff)\.`)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var keys []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if i := strings.IndexByte(line, ' '); i >= 0 {
			line = line[:i]
		}
		keys = append(keys, line)
	}
	return keys
}

// attributeDriverNames finds attribute-selected filter/diff drivers so their
// config overrides can be installed even when the config keys are absent.
func attributeDriverNames(dir string) (filters, diffs []string) {
	paths := []string{
		filepath.Join(dir, ".gitattributes"),
		filepath.Join(dir, ".git", "info", "attributes"),
	}
	seenF, seenD := map[string]bool{}, map[string]bool{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			for _, field := range strings.Fields(line) {
				if strings.HasPrefix(field, "filter=") {
					if name := strings.TrimPrefix(field, "filter="); name != "" && !seenF[name] {
						seenF[name] = true
						filters = append(filters, name)
					}
				}
				if strings.HasPrefix(field, "diff=") {
					if name := strings.TrimPrefix(field, "diff="); name != "" && !seenD[name] {
						seenD[name] = true
						diffs = append(diffs, name)
					}
				}
			}
		}
	}
	return filters, diffs
}

// ParseReadArgv recognizes the Git read commands that may run without
// approval. It parses shell-like quoting without performing expansion. The
// command must be exactly: git <read-subcommand> [args]. Global Git options,
// aliases, shell expansion, and command chaining are rejected here.
func ParseReadArgv(command string) ([]string, bool) {
	words, ok := policy.SplitShellWords(command)
	if !ok || len(words) < 2 || words[0] != "git" {
		return nil, false
	}
	switch words[1] {
	case "status", "diff", "log", "show", "ls-files", "blame":
	case "stash":
		if len(words) < 3 || words[2] != "list" {
			return nil, false
		}
	default:
		return nil, false
	}
	for _, arg := range words[2:] {
		if arg == "--" {
			break
		}
		switch {
		case arg == "--output", strings.HasPrefix(arg, "--output="),
			arg == "--ext-diff", arg == "--textconv",
			arg == "--show-signature", arg == "--help", arg == "-h",
			arg == "--paginate", arg == "-p" && words[1] == "stash",
			arg == "--no-index", arg == "--contents",
			strings.HasPrefix(arg, "--contents="),
			arg == "--src-prefix", strings.HasPrefix(arg, "--src-prefix="),
			arg == "--dst-prefix", strings.HasPrefix(arg, "--dst-prefix="):
			return nil, false
		}
	}
	return words[1:], true
}

// ParseObjectID extracts a full object ID from command output that may also
// contain Git warnings (for example, CRLF conversion notices on Windows).
// Only a complete hexadecimal object ID is accepted.
func ParseObjectID(out string) string {
	for _, field := range strings.Fields(out) {
		if len(field) != 40 && len(field) != 64 {
			continue
		}
		valid := true
		for _, r := range field {
			if !isHexDigit(r) {
				valid = false
				break
			}
		}
		if valid {
			return field
		}
	}
	return ""
}

func isHexDigit(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}
