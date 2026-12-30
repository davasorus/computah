package policy

import (
	"path"
	"path/filepath"
	"strings"
)

// DefaultProtectedPatterns covers common private-key, certificate,
// environment, and cloud/SSH/Kubernetes credential names. Callers append
// configured patterns to this list.
var DefaultProtectedPatterns = []string{
	"*.pem", "*.key", "id_rsa*", "id_ed25519*", "*.pfx", "*.p12", "*.keystore",
	".env", ".env.*", "*.env",
	".npmrc", ".pypirc", ".netrc", ".git-credentials", ".htpasswd",
	".aws/credentials", ".aws/config", "credentials", "credentials.json",
	"authorized_keys", "known_hosts", "*.kdbx", "*.ovpn",
	".docker/config.json", ".kube/config",
}

// IsProtected reports whether rel matches a protected name. Patterns are
// matched with filepath.Match against both the relative path and the bare
// filename. Matching is case-insensitive so case-variant filesystems cannot
// bypass a default such as ".ENV". A ".git" path component is always
// protected because config and hooks execute code.
//
// The caller supplies the complete pattern list, including any defaults.
func IsProtected(rel string, patterns []string) bool {
	parts := strings.Split(strings.ToLower(path.Clean(filepath.ToSlash(rel))), "/")
	for _, p := range parts {
		if p == ".git" { // config and hooks execute code
			return true
		}
	}
	for _, raw := range patterns {
		pat := strings.ToLower(raw)
		dir, tree := strings.CutSuffix(pat, "/*")
		for i := range parts {
			if protectedMatch(pat, strings.Join(parts[i:], "/")) {
				return true
			}
			for j := i + 1; tree && j < len(parts); j++ {
				if protectedMatch(dir, strings.Join(parts[i:j], "/")) {
					return true
				}
			}
		}
	}
	return false
}

func protectedMatch(pattern, name string) bool {
	ok, _ := filepath.Match(pattern, name)
	if ok {
		return true
	}
	ok, _ = filepath.Match(pattern, strings.ToLower(name))
	return ok
}
