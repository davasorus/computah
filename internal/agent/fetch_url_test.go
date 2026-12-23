package agent

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestValidateFetchURL(t *testing.T) {
	valid := []string{
		"https://example.com/path?q=1",
		"http://example.com",
		"https://8.8.8.8/dns-query",
	}
	for _, raw := range valid {
		if _, err := validateFetchURL(raw); err != nil {
			t.Errorf("validateFetchURL(%q) rejected a public URL: %v", raw, err)
		}
	}
	invalid := []string{
		"",
		"file:///etc/passwd",
		"gopher://example.com/",
		"ftp://example.com/file",
		"http:///no-host",
		"http://user:pass@example.com/",
		"http://127.0.0.1/",
		"http://127.0.0.1:8080/admin",
		"http://localhost/",
		"http://[::1]/",
		"http://10.0.0.5/",
		"http://172.16.4.2/",
		"http://192.168.1.1/router",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/",
		"http://0.0.0.0/",
		"http://224.0.0.1/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[::ffff:169.254.169.254]/",
	}
	for _, raw := range invalid {
		if _, err := validateFetchURL(raw); err == nil {
			t.Errorf("validateFetchURL(%q) accepted a forbidden URL", raw)
		}
	}
}

func TestFetchIPAllowed(t *testing.T) {
	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if !fetchIPAllowed(net.ParseIP(s)) {
			t.Errorf("public IP %s must be allowed", s)
		}
	}
	blocked := []string{
		"127.0.0.1", "10.1.2.3", "172.31.255.255", "192.168.0.1",
		"169.254.169.254", "100.64.0.1", "0.1.2.3", "224.0.0.1",
		"::1", "fe80::1", "fc00::1", "ff02::1", "::",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254",
	}
	for _, s := range blocked {
		if fetchIPAllowed(net.ParseIP(s)) {
			t.Errorf("non-public IP %s must be blocked", s)
		}
	}
	if fetchIPAllowed(nil) {
		t.Error("nil IP must be blocked")
	}
}

func TestFetchClientBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret local service"))
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := fetchClient().Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("loopback fetch must be refused")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFetchClientBlocksRedirectToLoopback(t *testing.T) {
	// Use the validate/check path directly: a public-looking redirect target
	// that points at loopback must fail validation.
	req := &http.Request{URL: mustParseURL(t, "http://127.0.0.1:8080/admin")}
	client := fetchClient()
	if err := client.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("redirect to loopback must be rejected")
	}
	req.URL = mustParseURL(t, "http://169.254.169.254/latest/meta-data/")
	if err := client.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("redirect to link-local metadata must be rejected")
	}
	req.URL = mustParseURL(t, "file:///etc/passwd")
	if err := client.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("redirect to a non-HTTP scheme must be rejected")
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
