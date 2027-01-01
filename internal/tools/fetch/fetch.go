// Package fetch implements the outbound HTTP policy for the fetch_url tool.
// It has no agent, runtime, session, or frontend dependencies.
package fetch

import (
	"context"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The policy is:
//   - only http and https URLs, with no embedded credentials;
//   - every resolved address must be globally routable unicast;
//   - redirects are revalidated from scratch;
//   - DNS resolution happens once and the validated address is pinned for the
//     connection, so a hostname cannot resolve to a safe address during the
//     check and a private address at dial time (DNS rebinding).

var errBlocked = fmt.Errorf("fetch_url: destination is not allowed")

// ValidateURL parses and checks the URL itself. Host resolution and IP checks
// happen in the guarded transport, which sees the final URL after redirects.
func ValidateURL(raw string) (*url.URL, error) {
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
	lowerHost := strings.TrimSuffix(strings.ToLower(host), ".")
	if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") {
		return nil, fmt.Errorf("%w: %s", errBlocked, host)
	}
	if ip := net.ParseIP(host); ip != nil && !IPAllowed(ip) {
		return nil, fmt.Errorf("%w: %s", errBlocked, host)
	}
	return u, nil
}

// IPAllowed reports whether an address is safe for an outbound tool fetch.
func IPAllowed(ip net.IP) bool {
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
	// Carrier-grade NAT (100.64.0.0/10) is not globally routable.
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return false
	}
	return ip.IsGlobalUnicast()
}

// Transport validates DNS results and connects only to checked addresses.
// Resolution and connection stay in the same dial operation to prevent DNS
// rebinding between the check and connect.
func Transport() *http.Transport {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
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
			return nil, fmt.Errorf("%w: %s did not resolve", errBlocked, host)
		}
		for _, ip := range ips {
			if !IPAllowed(ip.IP) {
				return nil, fmt.Errorf("%w: %s resolves to %s", errBlocked, host, ip.IP)
			}
		}
		// Try every validated address in resolver order. The first address can
		// be unreachable (for example IPv6 on an IPv4-only network).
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

// Client is a dedicated client for fetch_url. Every redirect target passes
// the same destination policy, including private-address and scheme checks.
func Client() *http.Client {
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: Transport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("fetch_url: too many redirects")
			}
			_, err := ValidateURL(req.URL.String())
			return err
		},
	}
}

// HTMLToText extracts readable text from an HTML document with the standard
// library only. It drops script, style, head, and comment content, turns block
// boundaries into newlines, decodes entities, and collapses whitespace. It is
// intentionally small and not a full HTML5 parser.
func HTMLToText(src string) string {
	var out strings.Builder
	skipTag := ""
	for i := 0; i < len(src); {
		if src[i] != '<' {
			next := strings.IndexByte(src[i:], '<')
			if next < 0 {
				next = len(src) - i
			}
			if skipTag == "" {
				out.WriteString(html.UnescapeString(src[i : i+next]))
			}
			i += next
			continue
		}
		end := strings.IndexByte(src[i:], '>')
		if end < 0 {
			break
		}
		tag := src[i+1 : i+end]
		i += end + 1
		if strings.HasPrefix(tag, "!--") {
			if !strings.HasSuffix(strings.TrimSpace(tag), "--") {
				if closeRel := strings.Index(src[i:], "-->"); closeRel >= 0 {
					i += closeRel + 3
				}
			}
			continue
		}
		trimmed := strings.TrimSpace(tag)
		closing := strings.HasPrefix(trimmed, "/")
		name := strings.ToLower(strings.TrimPrefix(trimmed, "/"))
		if idx := strings.IndexAny(name, " \t\r\n/"); idx >= 0 {
			name = name[:idx]
		}
		if skipTag != "" {
			if closing && name == skipTag {
				skipTag = ""
			}
			continue
		}
		switch name {
		case "script", "style", "head", "template", "noscript", "svg":
			if !closing {
				skipTag = name
			}
			continue
		case "br", "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6",
			"section", "article", "header", "footer", "ul", "ol", "table", "pre",
			"blockquote", "hr", "title":
			out.WriteByte('\n')
		}
	}
	lines := strings.Split(out.String(), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
