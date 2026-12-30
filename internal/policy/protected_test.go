package policy

import "testing"

func TestIsProtected(t *testing.T) {
	patterns := append(append([]string(nil), DefaultProtectedPatterns...), "secrets/*")
	cases := []struct {
		path string
		want bool
	}{
		{"server.pem", true},
		{"deploy.key", true},
		{"id_rsa", true},
		{"id_rsa.pub", true},
		{"id_ed25519", true},
		{".env", true},
		{".env.local", true},
		{"config.env", true},
		{".ENV", true},
		{".aws/credentials", true},
		{"sub/.aws/config", true},
		{".docker/config.json", true},
		{".kube/config", true},
		{"credentials", true},
		{"credentials.json", true},
		{"secrets/prod.json", true},
		{"sub/dir/secrets/prod.json", true},
		{"src/.git/config", true},
		{".git/hooks/pre-commit", true},
		{"main.go", false},
		{"src/main.go", false},
		{"README.md", false},
		{"environment.go", false},
		{"my.env.go", false},
	}
	for _, tc := range cases {
		if got := IsProtected(tc.path, patterns); got != tc.want {
			t.Errorf("IsProtected(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestIsProtectedCustomPatterns(t *testing.T) {
	patterns := []string{"*.secret", "private/*"}
	if !IsProtected("token.secret", patterns) {
		t.Fatal("custom glob must protect a matching file")
	}
	if !IsProtected("private/key.txt", patterns) {
		t.Fatal("custom tree pattern must protect a child")
	}
	if IsProtected("public/key.txt", patterns) {
		t.Fatal("unrelated path must not be protected")
	}
}
