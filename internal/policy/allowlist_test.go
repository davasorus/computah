package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testAllowHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestParseAllowRuleRejectsUnsafePrefixes(t *testing.T) {
	blocked := []string{
		"go *", "git *", "*", "rg --pre *", "rg --hostname-bin *",
		"tree -o *", "tree --output *", "file -C *", "file -m *",
		"rg; rm *", "rg $(id) *", "rg a\nb *",
	}
	for _, entry := range blocked {
		if rule, err := ParseAllowRule(entry); err == nil {
			t.Errorf("ParseAllowRule(%q) accepted %+v", entry, rule)
		}
	}
	allowed := []string{"go test ./...", "rg *", "@legacy-exact", "rg pattern *", "echo *"}
	for _, entry := range allowed {
		if _, err := ParseAllowRule(entry); err != nil {
			t.Errorf("ParseAllowRule(%q): %v", entry, err)
		}
	}
}

func TestAllowRuleDefaultsToExactAndScope(t *testing.T) {
	testAllowHome(t)
	root := t.TempDir()
	if msg := AppendExactAllow("go test ./...", root); msg != "" {
		t.Fatalf("append exact: %s", msg)
	}
	cases := []struct {
		cmd  string
		dir  string
		want bool
	}{
		{"go test ./...", root, true},
		{"go test ./...", filepath.Join(root, "sub"), false},
		{"go test ./other", root, false},
		{"go test ./... && rm -rf /", root, false},
		{"go test ./...\nrm -rf /", root, false},
	}
	for _, tc := range cases {
		_, got := MatchAllowRules(UserAllowRules(), tc.cmd, tc.dir)
		if got != tc.want {
			t.Errorf("MatchAllowRules(%q, %q) = %v, want %v", tc.cmd, tc.dir, got, tc.want)
		}
	}
}

func TestAllowRuleMatchesNormalizesCommand(t *testing.T) {
	rule := AllowRule{Kind: AllowKindExact, Value: "go test ./...", Scope: "/tmp/scope"}
	if !AllowRuleMatches(rule, "  go   test\t./...  ", "/tmp/scope") {
		t.Fatal("normalized exact rule must match")
	}
	if AllowRuleMatches(rule, "go test ./...", "/tmp/other") {
		t.Fatal("scoped rule must not match another directory")
	}
}

func TestPrefixAllowRuleValidatesTrailingOptions(t *testing.T) {
	home := testAllowHome(t)
	root := t.TempDir()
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
		{"tree -a src", true},
		{"tree -o /tmp/evil src", false},
		{"file main.go", true},
		{"file -m /tmp/magic main.go", false},
	}
	for _, tc := range cases {
		_, got := MatchAllowRules(UserAllowRules(), tc.cmd, root)
		if got != tc.want {
			t.Errorf("MatchAllowRules(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestAppendAndRevokeAllowRule(t *testing.T) {
	testAllowHome(t)
	root := t.TempDir()
	if msg := AppendAllowRule(AllowRule{Kind: AllowKindExact, Value: "rg alpha", Scope: CanonicalScope(root)}); msg != "" {
		t.Fatalf("append exact: %s", msg)
	}
	if msg := AppendAllowRule(AllowRule{Kind: AllowKindPrefix, Value: "rg", Scope: CanonicalScope(root)}); msg != "" {
		t.Fatalf("append prefix: %s", msg)
	}
	rules := UserAllowRules()
	if len(rules) != 2 {
		t.Fatalf("rules = %d, want 2: %+v", len(rules), rules)
	}
	if rules[0].Kind != AllowKindExact || rules[0].Value != "rg alpha" {
		t.Fatalf("first rule = %+v", rules[0])
	}
	if rules[1].Kind != AllowKindPrefix || rules[1].Value != "rg" {
		t.Fatalf("second rule = %+v", rules[1])
	}
	if msg := AppendAllowRule(rules[0]); msg != "" {
		t.Fatalf("duplicate append: %s", msg)
	}
	if len(UserAllowRules()) != 2 {
		t.Fatal("duplicate rule must not be stored")
	}
	rule, msg := RevokeAllowRule(1)
	if msg != "" {
		t.Fatalf("revoke: %s", msg)
	}
	if rule.Value != "rg alpha" {
		t.Fatalf("revoked = %+v", rule)
	}
	if _, msg := RevokeAllowRule(2); !strings.Contains(msg, "not found") {
		t.Fatalf("out-of-range revoke message = %q", msg)
	}
}

func TestUnsafeHandEditedAllowPrefixDoesNotMatch(t *testing.T) {
	home := testAllowHome(t)
	dir := filepath.Join(home, ".agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "allow.txt"), []byte("go *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := MatchAllowRules(UserAllowRules(), "go run . migrate", "/tmp/project"); ok {
		t.Fatal("hand-edited unsafe prefix must not auto-approve")
	}
}

func TestAllowRuleRoundTripsRuleSyntax(t *testing.T) {
	values := []string{"go test ./...", "ls *.go", "@make build", "#note", "echo *"}
	for _, value := range values {
		rule := AllowRule{Kind: AllowKindExact, Value: value, Scope: "/tmp/scope"}
		parsed, err := ParseAllowRule(rule.String())
		if err != nil {
			t.Errorf("ParseAllowRule(%q): %v", rule.String(), err)
			continue
		}
		if parsed.Kind != rule.Kind || parsed.Value != rule.Value || parsed.Scope != rule.Scope {
			t.Errorf("round trip %q produced %+v", rule.String(), parsed)
		}
	}
}

func TestAppendExactAllowStoresLiteralShellCommand(t *testing.T) {
	testAllowHome(t)
	root := t.TempDir()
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
		if msg := AppendExactAllow(cmd, root); msg != "" {
			t.Errorf("AppendExactAllow(%q): %s", cmd, msg)
		}
	}
	for _, cmd := range commands {
		rule, ok := MatchAllowRules(UserAllowRules(), cmd, root)
		if !ok || rule.Kind != AllowKindExact {
			t.Errorf("saved exact command %q must match, got rule=%+v ok=%v", cmd, rule, ok)
		}
		if _, ok := MatchAllowRules(UserAllowRules(), cmd+" extra", root); ok {
			t.Errorf("exact command %q must not approve a different command", cmd)
		}
	}
	data, err := os.ReadFile(filepath.Join(AllowFile()))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"cd /tmp && go test ./...\t" + CanonicalScope(root),
		"git log --oneline | head -5\t" + CanonicalScope(root),
		"@@make build\t" + CanonicalScope(root),
		"@echo done*\t" + CanonicalScope(root),
		"@#note\t" + CanonicalScope(root),
	} {
		if !strings.Contains(string(data), line+"\n") {
			t.Errorf("allow.txt missing %q:\n%s", line, data)
		}
	}
}

func TestAppendExactAllowRejectsMultiline(t *testing.T) {
	testAllowHome(t)
	if msg := AppendExactAllow("echo one\necho two", t.TempDir()); !strings.Contains(msg, "multi-line") {
		t.Fatalf("multi-line message = %q", msg)
	}
}

func TestWriteAllowRulesRefusesSymlink(t *testing.T) {
	home := testAllowHome(t)
	dir := filepath.Join(home, ".agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "target.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "allow.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if msg := WriteAllowRules([]AllowRule{{Kind: AllowKindExact, Value: "pwd"}}); !strings.Contains(msg, "symlink") {
		t.Fatalf("symlink write message = %q", msg)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Fatalf("symlink target changed to %q", data)
	}
}
