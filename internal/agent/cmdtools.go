// Command tools — user-defined tools without recompiling.
//
// MCP is the heavyweight plugin path (a running server, its own protocol);
// this is the lightweight one: drop a manifest in .agent/tools/<name>.json
// describing a tool and the executable that backs it, and it joins the
// registry at startup. Wrap a PowerShell deploy script, a curl one-liner, a
// Python analyzer — anything runnable — as a first-class tool the model can
// call, with typed arguments it can't typo.
//
//	.agent/tools/deploy_status.json
//	{
//	  "name": "deploy_status",
//	  "description": "Check the deploy status of a service in an environment.",
//	  "command": ["pwsh", "-File", "scripts/DeployStatus.ps1"],
//	  "parameters": {
//	    "service": {"type": "string", "description": "Service name", "required": true},
//	    "env":     {"type": "string", "description": "dev|stage|prod"}
//	  },
//	  "read_only": true,
//	  "timeout_sec": 60
//	}
//
// The model's typed arguments are passed to the executable two ways, so the
// script can consume whichever is convenient: as --key value flags appended
// to the command, AND as a JSON object on stdin. The command runs in the
// workdir; stdout+stderr (capped) come back as the tool result.
//
// Safety: personal tools in ~/.agent/tools and repo-local tools in
// .agent/tools are executable extensions. Repo-local tools require a persisted
// trust decision that binds the canonical repository path and current manifest
// contents. A manifest cannot grant itself read-only privilege; users must
// explicitly trust the repository and approve manifest changes.
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
)

type cmdToolParam struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

type cmdToolManifest struct {
	Name        string                  `json:"name"`
	Description string                  `json:"description"`
	Command     []string                `json:"command"` // argv; parameters appended as --key value
	Parameters  map[string]cmdToolParam `json:"parameters"`
	ReadOnly    bool                    `json:"read_only"`
	TimeoutSec  int                     `json:"timeout_sec"`
}

type trustedToolRepo struct {
	Root        string `json:"root"`
	Fingerprint string `json:"fingerprint"`
}

type toolTrustFile struct {
	Repositories []trustedToolRepo `json:"repositories"`
}

// Command-tool policy. Manifests may declare read_only for compatibility,
// but only explicit user config grants read-only or prompt-free execution.
var (
	commandToolReadOnlyNames    []string
	commandToolAutoApproveNames []string
)

// autoApprovedCommandTools holds explicit prompt-free command tool names.
var autoApprovedCommandTools = map[string]bool{}

func commandToolPolicy(name string) (bool, bool) {
	return toolNameListed(commandToolReadOnlyNames, name), toolNameListed(commandToolAutoApproveNames, name)
}

var toolTrustMu sync.Mutex

// commandToolDirFingerprint binds the trust decision to the exact repository
// tool directory contents. A new or edited manifest, or a script it invokes,
// invalidates prior trust. Script paths are considered only when they resolve
// to a regular file inside the repository.
func commandToolDirFingerprint(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	h := sha256.New()
	root := canonicalToolRoot(filepath.Dir(filepath.Dir(dir)))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		manifestPath := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(entry.Name()))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})

		var manifest cmdToolManifest
		if json.Unmarshal(data, &manifest) != nil {
			continue
		}
		for _, arg := range manifest.Command {
			candidate := arg
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(root, candidate)
			}
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				continue // executable on PATH, option, or missing file
			}
			rel, err := filepath.Rel(root, resolved)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			info, err := os.Stat(resolved)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			script, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			_, _ = h.Write([]byte(filepath.ToSlash(rel)))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(script)
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func canonicalToolRoot(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

func toolTrustPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agent", "trusted-tools.json"), nil
}

func readToolTrust() (toolTrustFile, error) {
	path, err := toolTrustPath()
	if err != nil {
		return toolTrustFile{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return toolTrustFile{}, nil
		}
		return toolTrustFile{}, err
	}
	var trust toolTrustFile
	if err := json.Unmarshal(data, &trust); err != nil {
		return toolTrustFile{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return trust, nil
}

// commandToolsTrusted reports whether root's current repository tool manifests
// match a persisted user trust decision.
func commandToolsTrusted(root string) bool {
	canonical := canonicalToolRoot(root)
	dir := filepath.Join(canonical, ".agent", "tools")
	fingerprint, err := commandToolDirFingerprint(dir)
	if err != nil || fingerprint == "" {
		return false
	}
	trust, err := readToolTrust()
	if err != nil {
		return false
	}
	for _, repo := range trust.Repositories {
		if filepath.Clean(repo.Root) == canonical && repo.Fingerprint == fingerprint {
			return true
		}
	}
	return false
}

// TrustCommandTools records explicit user trust for the current repository
// manifest set. It returns the number of trusted manifests. Any later manifest
// change requires a new trust decision.
func TrustCommandTools(root string) (int, error) {
	canonical := canonicalToolRoot(root)
	dir := filepath.Join(canonical, ".agent", "tools")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, fmt.Errorf("no command-tool manifests found in %s", dir)
		}
		return 0, fmt.Errorf("read %s: %w", dir, err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			count++
		}
	}
	if count == 0 {
		return 0, fmt.Errorf("no command-tool manifests found in %s", dir)
	}
	fingerprint, err := commandToolDirFingerprint(dir)
	if err != nil {
		return 0, err
	}

	toolTrustMu.Lock()
	defer toolTrustMu.Unlock()
	trust, err := readToolTrust()
	if err != nil {
		return 0, err
	}
	repos := trust.Repositories[:0]
	for _, repo := range trust.Repositories {
		if filepath.Clean(repo.Root) != canonical {
			repos = append(repos, repo)
		}
	}
	trust.Repositories = append(repos, trustedToolRepo{Root: canonical, Fingerprint: fingerprint})
	path, err := toolTrustPath()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	data, err := json.MarshalIndent(trust, "", "  ")
	if err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trusted-tools-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return 0, err
	}
	return count, nil
}

// loadCommandTools scans personal then repo-local tool dirs; repo wins on a
// name clash, and neither may shadow a built-in tool. Repository-local tools
// load only after an explicit trust decision. The decision binds to the
// canonical repository path and the exact manifest bytes.
func loadCommandTools(root string) {
	loadCommandToolsForRuntime(DefaultRuntime(), root)
}

// loadCommandToolsForRuntime loads command tools into one Runtime.
func loadCommandToolsForRuntime(rt *Runtime, root string) {
	type toolDir struct {
		path     string
		trusted  bool
		personal bool
	}
	dirs := []toolDir{}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, toolDir{path: filepath.Join(home, ".agent", "tools"), trusted: true, personal: true})
	}
	repoDir := filepath.Join(root, ".agent", "tools")
	dirs = append(dirs, toolDir{path: repoDir, trusted: commandToolsTrusted(root)})

	loaded := map[string]bool{}
	var names []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir.path)
		if err != nil {
			continue
		}
		if !dir.trusted {
			hasManifest := false
			for _, entry := range entries {
				hasManifest = hasManifest || (!entry.IsDir() && strings.HasSuffix(entry.Name(), ".json"))
			}
			if hasManifest {
				core.EmitStatus("repository command tools not loaded — run `computah trust-tools` to trust this repository")
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir.path, e.Name()))
			if err != nil {
				continue
			}
			var m cmdToolManifest
			if err := json.Unmarshal(data, &m); err != nil {
				core.EmitStatus("command tool " + core.LogSafe(e.Name()) + ": bad manifest (" + fmt.Sprint(err) + ") — skipped")
				continue
			}
			if m.Name == "" || len(m.Command) == 0 {
				core.EmitStatus("command tool " + core.LogSafe(e.Name()) + ": needs a name and a non-empty command — skipped")
				continue
			}
			if _, isBuiltin := rt.ToolRegistry().lookup(m.Name); isBuiltin && !loaded[m.Name] {
				core.EmitStatus("command tool " + core.LogSafe(m.Name) + " ignored — shadows a built-in tool")
				continue
			}
			rt.ToolRegistry().register(makeCommandTool(m, root))
			readOnly, autoApprove := commandToolPolicy(m.Name)
			if readOnly {
				rt.ToolRegistry().setReadOnly(m.Name, true)
			}
			if autoApprove {
				autoApprovedCommandTools[m.Name] = true
			}
			if m.ReadOnly && !readOnly {
				core.EmitStatus("command tool " + core.LogSafe(m.Name) + " requires approval; add it to config read_only_tools to classify it as read-only")
			}
			if !loaded[m.Name] {
				names = append(names, m.Name)
			}
			loaded[m.Name] = true
		}
	}
	if len(names) > 0 {
		rt.ToolRegistry().buildSchemas()
		sort.Strings(names)
		core.EmitStatus("command tools: " + strings.Join(names, " "))
	}
}

// makeCommandTool turns a manifest into a registry Tool.
func makeCommandTool(m cmdToolManifest, root string) Tool {
	props := map[string]any{}
	var required []string
	for pname, p := range m.Parameters {
		typ := p.Type
		if typ == "" {
			typ = "string"
		}
		props[pname] = map[string]any{"type": typ, "description": p.Description}
		if p.Required {
			required = append(required, pname)
		}
	}
	desc := m.Description
	if desc == "" {
		desc = "User-defined command tool: " + m.Name
	}
	timeout := commandTimeout
	if m.TimeoutSec > 0 {
		timeout = time.Duration(m.TimeoutSec) * time.Second
	}
	return Tool{
		Name:     m.Name,
		Desc:     desc,
		Props:    props,
		Required: required,
		Handler: func(s *Sandbox, args toolArgs) string {
			return runCommandTool(s, m, root, timeout, args)
		},
	}
}

func runCommandTool(s *Sandbox, m cmdToolManifest, root string, timeout time.Duration, args toolArgs) string {
	ctx := args.context()
	rt := args.runtime()
	// Validate required parameters up front.
	for pname, p := range m.Parameters {
		if p.Required {
			if _, ok := args[pname]; !ok {
				return fmt.Sprintf("ERROR: %s requires parameter %q", m.Name, pname)
			}
		}
	}
	// Build argv: manifest command + --key value for each provided param.
	argv := append([]string{}, m.Command...)
	// Deterministic flag order so calls are reproducible / cache-friendly.
	var keys []string
	for k := range args.public() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, declared := m.Parameters[k]; !declared {
			continue // ignore args the manifest doesn't declare
		}
		argv = append(argv, "--"+k, fmt.Sprintf("%v", args[k]))
	}

	// Non-read-only command tools need approval, same gate as run_command.
	display := strings.Join(argv, " ")
	if !autoApprovedCommandTools[m.Name] && !assumeYes {
		core.EmitStatus("  ⚙ " + core.LogSafe(m.Name) + ": " + core.LogSafe(display))
		notifyApproval("run command tool: " + m.Name)
		if rt.Approvals().requestWithoutAlways("run command tool "+m.Name+"?", m.Name) == approveDeny {
			return "User declined to run the command tool " + m.Name + "."
		}
	} else {
		core.EmitStatus("  ⚙ " + core.LogSafe(m.Name) + " (approved)")
	}

	if out, ok := runHookContextForRuntime(ctx, rt, "pre_command", map[string]string{"cmd": display}); !ok {
		return "ERROR: blocked by the user's pre_command hook:\n" + tail(out, 2048)
	}
	stdinJSON, _ := json.Marshal(args.public())
	// Environment capture can run the login shell once and must not consume the
	// command's execution budget. Prepare it before starting the timeout.
	cmdEnv := commandEnvironmentFor(rt)
	cmdCtx, cancel := operationContextFrom(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, argv[0], argv[1:]...)
	cmd.Dir = root
	cmd.Env = cmdEnv
	cmd.Stdin = bytes.NewReader(stdinJSON)
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	untrack := trackProcessTree(cancel)
	defer untrack()
	out, err := cmd.CombinedOutput()
	result := strings.TrimSpace(string(out))
	if cmdCtx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("ERROR: %s timed out after %s. Partial output:\n%s", m.Name, timeout, tail(result, 2048))
	}
	if cmdCtx.Err() != nil {
		return fmt.Sprintf("ERROR: %s stopped because the current operation was canceled. Partial output:\n%s", m.Name, tail(result, 2048))
	}
	if err != nil {
		return fmt.Sprintf("%s exited with error (%v):\n%s", m.Name, err, tail(result, 4096))
	}
	if result == "" {
		return fmt.Sprintf("OK: %s completed (no output).", m.Name)
	}
	return tail(result, 8192)
}
