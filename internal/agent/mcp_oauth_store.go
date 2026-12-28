// OAuth credentials for remote MCP servers. The access token, refresh token,
// dynamically registered client identity, and token endpoint are stored as
// one file per configured server under ~/.agent/mcp-oauth/. A credential is
// bound to the server URL so changing the URL cannot send its token to a
// different origin.
package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/oauth2"
)

const mcpOAuthStoreVersion = 1

type mcpOAuthCredential struct {
	Version      int           `json:"version"`
	ServerURL    string        `json:"server_url"`
	ClientID     string        `json:"client_id"`
	ClientSecret string        `json:"client_secret,omitempty"`
	TokenURL     string        `json:"token_endpoint"`
	AuthStyle    int           `json:"auth_style,omitempty"`
	Token        *oauth2.Token `json:"token"`
}

// MCPOAuthStatus is the local credential state shown by `computah mcp status`
// and `computah doctor`. It never contains token material.
type MCPOAuthStatus struct {
	Name           string
	URL            string
	Path           string
	StaticToken    bool
	HasCredentials bool
	NeedsLogin     bool
	Expired        bool
	Refreshable    bool
	ExpiresAt      time.Time
	Detail         string
}

func mcpOAuthDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agent", "mcp-oauth"), nil
}

// The file name depends on the configured server name, not the URL. A URL
// change keeps the file discoverable by logout and replacement, while the
// ServerURL check prevents its credentials from being used for the new URL.
func mcpOAuthCredentialPath(name string) (string, error) {
	dir, err := mcpOAuthDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), nil
}

func loadMCPOAuthCredential(name string) (*mcpOAuthCredential, error) {
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cred mcpOAuthCredential
	if err := json.Unmarshal(data, &cred); err != nil {
		return nil, fmt.Errorf("parse OAuth credential: %w", err)
	}
	if cred.Version != mcpOAuthStoreVersion {
		return nil, fmt.Errorf("unsupported OAuth credential version %d", cred.Version)
	}
	if cred.ServerURL == "" || cred.ClientID == "" || cred.TokenURL == "" || cred.Token == nil || cred.Token.AccessToken == "" {
		return nil, errors.New("OAuth credential is incomplete")
	}
	return &cred, nil
}

func saveMCPOAuthCredential(name string, cred *mcpOAuthCredential) error {
	if cred == nil {
		return errors.New("nil OAuth credential")
	}
	cred.Version = mcpOAuthStoreVersion
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cred, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".oauth-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Rename(tmpName, path)
}

// RemoveMCPOAuthCredentials deletes the local OAuth session for a configured
// server name. It returns false when no credential file exists.
func RemoveMCPOAuthCredentials(name string) (bool, error) {
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		return false, err
	}
	removed := false
	if err := os.Remove(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	} else {
		removed = true
	}
	if err := os.Remove(path + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		// A stale lock file is harmless. Another process may hold it, and
		// Windows refuses to remove open files, so cleanup is best effort.
		return removed, nil
	}
	return removed, nil
}

// MCPOAuthStatusFor reports credential state without exposing secrets.
func MCPOAuthStatusFor(name string, cfg MCPServerConfig) MCPOAuthStatus {
	status := MCPOAuthStatus{Name: name, URL: cfg.URL}
	if cfg.URL == "" {
		status.Detail = "stdio transport; OAuth not used"
		return status
	}
	switch cfg.EffectiveAuthMode() {
	case "none":
		status.Detail = "no authentication"
		return status
	case "api_key":
		status.StaticToken = true
		if cfg.TokenEnv != "" {
			status.Detail = "API key from environment variable " + cfg.TokenEnv
		} else if cfg.Token != "" {
			status.Detail = "API key"
		} else {
			status.Detail = "API key headers"
		}
		return status
	}
	path, err := mcpOAuthCredentialPath(name)
	if err != nil {
		status.NeedsLogin = true
		status.Detail = "cannot locate OAuth credential directory: " + err.Error()
		return status
	}
	status.Path = path
	cred, err := loadMCPOAuthCredential(name)
	if err != nil {
		status.NeedsLogin = true
		status.Detail = "saved OAuth credential is unusable; run `computah mcp login " + name + "`"
		return status
	}
	if cred == nil {
		status.NeedsLogin = true
		status.Detail = "OAuth sign-in required"
		return status
	}
	if cred.ServerURL != canonicalMCPOAuthURL(cfg.URL) {
		status.NeedsLogin = true
		status.Detail = "saved OAuth credential belongs to a different URL"
		return status
	}
	status.HasCredentials = true
	status.ExpiresAt = cred.Token.Expiry
	status.Refreshable = cred.Token.RefreshToken != ""
	status.Expired = !cred.Token.Valid()
	switch {
	case status.Expired && !status.Refreshable:
		status.NeedsLogin = true
		status.Detail = "OAuth token expired; sign in again"
	case status.Expired:
		status.Detail = "OAuth access token expired; refresh available"
	case !cred.Token.Expiry.IsZero():
		status.Detail = "OAuth signed in; expires " + cred.Token.Expiry.Local().Format(time.RFC1123)
	default:
		status.Detail = "OAuth signed in"
	}
	return status
}
