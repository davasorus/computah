package policy

import (
	"reflect"
	"testing"
)

func TestSplitShellWords(t *testing.T) {
	cases := []struct {
		in   string
		want []string
		ok   bool
	}{
		{"git status --short", []string{"git", "status", "--short"}, true},
		{`git log --pretty=format:'%h %s'`, []string{"git", "log", "--pretty=format:%h %s"}, true},
		{`rg "a b" src`, []string{"rg", "a b", "src"}, true},
		{"echo a\tb", []string{"echo", "a", "b"}, true},
		{`echo "a b"`, []string{"echo", "a b"}, true},
		{`echo "a$b"`, nil, false},
		{"echo $(id)", nil, false},
		{"echo `id`", nil, false},
		{"a && b", nil, false},
		{"a | b", nil, false},
		{"a > out", nil, false},
		{`echo 'unbalanced`, nil, false},
		{`echo "unbalanced`, nil, false},
		{`echo trailing\`, nil, false},
		{"", nil, false},
		{"   ", nil, false},
		{`one two`, []string{"one", "two"}, true},
		{"  one\t two  ", []string{"one", "two"}, true},
		{`one\ two`, []string{"one two"}, true},
		{`'one two'`, []string{"one two"}, true},
		{`a"b"c`, []string{"abc"}, true},
		{`"a\"b"`, []string{`a"b`}, true},
		{`"a\\b"`, []string{`a\b`}, true},
	}
	for _, tc := range cases {
		got, ok := SplitShellWords(tc.in)
		if ok != tc.ok || (tc.ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("SplitShellWords(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSafeReadOnlyCommand(t *testing.T) {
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
		{"which ls", true},
		{"which -a ls", true},
		{"cat main.go", true},
		{"pwd", true},
		{"go test ./...", false},
		{"rm -rf /tmp/x", false},
		{"rg $(id)", false},
	}
	for _, tc := range cases {
		if got := SafeReadOnlyCommand(tc.cmd); got != tc.want {
			t.Errorf("SafeReadOnlyCommand(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestAllowRuleSafe(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"rg", true},
		{"rg pattern", true},
		{"rg --pre ./evil", false},
		{"tree", true},
		{"tree -o /tmp/x", false},
		{"file", true},
		{"file -m /tmp/magic", false},
		{"ls", true},
		{"which -a", true},
		{"go", false},
		{"go test ./...", false},
		{"git", false},
		{"rg $(id)", false},
	}
	for _, tc := range cases {
		if got := AllowRuleSafe(tc.value); got != tc.want {
			t.Errorf("AllowRuleSafe(%q) = %v, want %v", tc.value, got, tc.want)
		}
	}
}
