package agent

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// fetch_url is an outbound request to an arbitrary model-chosen destination.
// Without a destination policy, a prompt-injected model can read cloud
// metadata endpoints (169.254.169.254), localhost admin services, or the
// RFC1918 LAN, then exfiltrate the response through its next message.
//
// The policy below is:
//   - only http and https URLs, with no embedded credentials;
//   - every resolved address must be globally routable unicast;
//   - redirects are revalidated from scratch;
//   - DNS resolution happens once and the validated address is pinned for the
//     connection, so a hostname cannot resolve to a safe address during the
//     check and a private address at dial time (DNS rebinding).

var errFetchBlocked = fmt.Errorf("fetch_url: destination is not allowed")

// validateFetchURL parses and checks the URL itself. Host resolution and IP
// checks happen in the guarded transport, which sees the final URL after
// redirects too.
func validateFetchURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("fetch_url: invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("fetch_url: only http and https are allowed")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("fetch_url: URL has no host")
	}
	if u.User != nil {
		return nil, fmt.Errorf("fetch_url: credentials in URLs are not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("fetch_url: URL has no host")
	}
	// Localhost names never designate a public service. Reject them here even
	// though the resolver would normally catch them in the guarded transport.
	// The dot-suffix check covers names such as app.localhost.
	lowerHost := strings.TrimSuffix(strings.ToLower(host), ".")
	if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") {
		return nil, fmt.Errorf("%w: %s", errFetchBlocked, host)
	}
	// A literal IP is checked immediately; names are checked after resolution.
	if ip := net.ParseIP(host); ip != nil && !fetchIPAllowed(ip) {
		return nil, fmt.Errorf("%w: %s", errFetchBlocked, host)
	}
	return u, nil
}

// fetchIPAllowed reports whether an address is safe for an outbound tool
// fetch. The list is intentionally strict: loopback, private, link-local,
// CGNAT, multicast, unspecified, and the IPv4-mapped forms of all of these
// are refused. Public documentation and examples remain allowed.
func fetchIPAllowed(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// Carrier-grade NAT (100.64.0.0/10) is not globally routable and often
	// reaches shared infrastructure.
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return false
	}
	// 0.0.0.0/8 includes more than the unspecified address on some stacks.
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return false
	}
	return ip.IsGlobalUnicast()
}

// fetchTransport validates DNS results and connects only to the checked
// address. Resolution and connection must stay in the same dial operation:
// if the host were resolved again here, a rebinding server could switch to a
// private address between the check and connect.
func fetchTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil // Proxy settings would move resolution to the proxy.
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("%w: %s did not resolve", errFetchBlocked, host)
		}
		for _, ip := range ips {
			if !fetchIPAllowed(ip.IP) {
				return nil, fmt.Errorf("%w: %s resolves to %s", errFetchBlocked, host, ip.IP)
			}
		}
		// Try every validated address in resolver order. The first address can
		// be unreachable (for example IPv6 on an IPv4-only network), so one
		// failure must not discard the remaining valid addresses. Every
		// address has already passed fetchIPAllowed, so trying the next one
		// cannot widen the destination policy. The Host header and TLS SNI
		// still use the original hostname through the Transport's request
		// handling.
		var errs []string
		for _, ip := range ips {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			errs = append(errs, fmt.Sprintf("%s: %v", ip.IP, err))
		}
		return nil, fmt.Errorf("fetch_url: all addresses for %s failed: %s", host, strings.Join(errs, "; "))
	}
	return base
}

// fetchClient is a dedicated client for fetch_url. It does not share
// httpClient's redirect behavior: every redirect target must pass the same
// destination policy, including private-address and scheme checks.
func fetchClient() *http.Client {
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: fetchTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("fetch_url: too many redirects")
			}
			_, err := validateFetchURL(req.URL.String())
			return err
		},
	}
}
