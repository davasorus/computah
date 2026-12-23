package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAllowRuleDefaultsToExactAndScope(t *testing.T) {
	setTestHome(t, t.TempDir())
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	if msg := appendExactAllow("go test ./...", curRoot); msg != "" {
		t.Fatalf("append exact: %s", msg)
	}
	cases := []struct {
		cmd  string
		dir  string
		want bool
	}{
		{"go test ./...", curRoot, true},
		{"go test ./...", filepath.Join(curRoot, "sub"), false},
		{"go test ./other", curRoot, false},
		{"go run . migrate", curRoot, false},
		{"go test ./... && rm -rf /", curRoot, false},
	}
	for _, tc := range cases {
		if got := autoApprovedIn(tc.cmd, tc.dir); got != tc.want {
			t.Errorf("autoApprovedIn(%q, %q) = %v, want %v", tc.cmd, tc.dir, got, tc.want)
		}
	}
}

func TestParseAllowRuleRejectsUnsafePrefixes(t *testing.T) {
	blocked := []string{
		"go *", "git *", "*",
		"rg --pre *", "rg --hostname-bin *", "tree -o *",
		"tree --output *", "file -C *", "file -m *",
	}
	for _, entry := range blocked {
		if rule, err := parseAllowRule(entry); err == nil {
			t.Errorf("parseAllowRule(%q) accepted %+v", entry, rule)
		}
	}
	allowed := []string{"go test ./...", "rg *", "@legacy-exact", "rg pattern *", "echo *"}
	for _, entry := range allowed {
		if _, err := parseAllowRule(entry); err != nil {
			t.Errorf("parseAllowRule(%q): %v", entry, err)
		}
	}
}

func TestPrefixAllowRulesValidateTrailingOptions(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	dir := filepath.Join(home, ".agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "rg *\ntree *\nfile *\n"
	if err := os.WriteFile(filepath.Join(dir, "allow.txt"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		cmd  string
		want bool
	}{
		{"rg pattern", true},
		{"rg --hidden pattern", true},
		{"rg --pre ./evil pattern", false},
		{"rg --pre=./evil pattern", false},
		{"rg --hostname-bin ./evil pattern", false},
		{"tree src", true},
		{"tree -a src", true},
		{"tree -o /tmp/evil src", false},
		{"tree --output /tmp/evil src", false},
		{"tree --output=/tmp/evil src", false},
		{"file main.go", true},
		{"file -C -m /tmp/magic", false},
		{"file -m /tmp/magic main.go", false},
		{"file --compile -m /tmp/magic", false},
	}
	for _, tc := range cases {
		if got := autoApprovedIn(tc.cmd, curRoot); got != tc.want {
			t.Errorf("autoApprovedIn(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestAppendAndRevokeAllowRule(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	if msg := appendAllow("rg alpha"); msg != "" {
		t.Fatalf("append exact: %s", msg)
	}
	if msg := appendAllow("rg *"); msg != "" {
		t.Fatalf("append prefix: %s", msg)
	}
	rules := userAllowRules()
	if len(rules) != 2 {
		t.Fatalf("rules = %d, want 2: %+v", len(rules), rules)
	}
	if rules[0].Kind != allowKindExact || rules[0].Value != "rg alpha" {
		t.Fatalf("first rule = %+v", rules[0])
	}
	if rules[1].Kind != allowKindPrefix || rules[1].Value != "rg" {
		t.Fatalf("second rule = %+v", rules[1])
	}
	if rules[0].Scope == "" || rules[1].Scope == "" {
		t.Fatal("interactive rules must be scoped to the approved directory")
	}

	rule, msg := revokeAllowRule(1)
	if msg != "" {
		t.Fatalf("revoke: %s", msg)
	}
	if rule.Value != "rg alpha" {
		t.Fatalf("revoked = %+v", rule)
	}
	rules = userAllowRules()
	if len(rules) != 1 || rules[0].Kind != allowKindPrefix {
		t.Fatalf("remaining rules = %+v", rules)
	}
	if _, msg := revokeAllowRule(2); !strings.Contains(msg, "not found") {
		t.Fatalf("out-of-range revoke message = %q", msg)
	}
}

func TestUnsafeHandEditedAllowPrefixDoesNotMatch(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	dir := filepath.Join(home, ".agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "allow.txt"), []byte("go *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if autoApprovedIn("go run . migrate", "/tmp/project") {
		t.Fatal("hand-edited unsafe prefix must not auto-approve")
	}
}

func TestAllowRuleNormalization(t *testing.T) {
	setTestHome(t, t.TempDir())
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	if msg := appendExactAllow("  go   test\t./...  ", curRoot); msg != "" {
		t.Fatalf("append normalized: %s", msg)
	}
	if !autoApprovedIn("go test ./...", curRoot) {
		t.Fatal("normalized exact rule must match")
	}
	rules := userAllowRules()
	if len(rules) != 1 || rules[0].Value != "go test ./..." {
		t.Fatalf("stored rule = %+v", rules)
	}
}

func TestAlwaysApprovalStoresExactShellCommand(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	commands := []string{
		"cd /tmp && go test ./...",
		"git log --oneline | head -5",
		"cat out.txt > copy.txt",
		"rg $(cat pattern.txt) src",
		"ls *.go",
		"@make build",
		"echo done*",
		"#note",
	}
	for _, cmd := range commands {
		if msg := appendExactAllow(cmd, curRoot); msg != "" {
			t.Errorf("appendExactAllow(%q): %s", cmd, msg)
		}
	}

	// Each approval must survive the write/read round trip and auto-approve
	// the complete command, and only that command, in the approved directory.
	// ls is skipped here because the built-in "ls " read-only prefix already
	// auto-approves it in every directory.
	for _, cmd := range commands {
		rule, ok := userAllowAutoApproveIn(cmd, curRoot)
		if !ok || rule.Kind != allowKindExact {
			t.Errorf("saved exact command %q must auto-approve, got rule=%+v ok=%v", cmd, rule, ok)
		}
		if strings.HasPrefix(cmd, "ls ") {
			continue
		}
		if autoApprovedIn(cmd+" extra", curRoot) {
			t.Errorf("exact command %q must not approve a different command", cmd)
		}
		if autoApprovedIn(cmd, filepath.Join(curRoot, "sub")) {
			t.Errorf("exact command %q must stay scoped to its directory", cmd)
		}
	}

	data, err := os.ReadFile(filepath.Join(home, ".agent", "allow.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"cd /tmp && go test ./...\t" + canonicalScope(curRoot),
		"git log --oneline | head -5\t" + canonicalScope(curRoot),
		"ls *.go\t" + canonicalScope(curRoot),
		"@@make build\t" + canonicalScope(curRoot),
		"@echo done*\t" + canonicalScope(curRoot),
		"@#note\t" + canonicalScope(curRoot),
	} {
		if !strings.Contains(string(data), line+"\n") {
			t.Errorf("allow.txt missing %q:\n%s", line, data)
		}
	}
}

func TestExactAllowRuleRoundTripsRuleSyntax(t *testing.T) {
	values := []string{"go test ./...", "ls *.go", "@make build", "#note", "echo *"}
	for _, value := range values {
		rule := allowRule{Kind: allowKindExact, Value: value, Scope: "/tmp/scope"}
		parsed, err := parseAllowRule(rule.String())
		if err != nil {
			t.Errorf("parseAllowRule(%q): %v", rule.String(), err)
			continue
		}
		if parsed.Kind != allowKindExact || parsed.Value != value || parsed.Scope != rule.Scope {
			t.Errorf("round trip %q produced %+v", rule.String(), parsed)
		}
	}
}

func TestPrefixAllowRuleStillRejectsShellSyntax(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	oldRoot := curRoot
	curRoot = t.TempDir()
	t.Cleanup(func() { curRoot = oldRoot })

	dir := filepath.Join(home, ".agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "allow.txt"), []byte("rg *\t"+canonicalScope(curRoot)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := map[string]bool{
		"rg pattern":              true,
		"rg --hidden pattern":     true,
		"rg pattern && rm -rf /":  false,
		"rg pattern | sh":         false,
		"rg $(cat pattern) src":   false,
		"rg pattern > result.txt": false,
		"rg pattern &":            false,
	}
	for cmd, want := range cases {
		if got := autoApprovedIn(cmd, curRoot); got != want {
			t.Errorf("autoApprovedIn(%q) = %v, want %v", cmd, got, want)
		}
	}
}
