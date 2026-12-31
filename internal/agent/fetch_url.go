// fetch_url is an outbound request to an arbitrary model-chosen destination.
// The destination policy, guarded transport, redirect checks, and HTML text
// extraction live in internal/tools/fetch. The agent keeps the tool handler,
// approval prompt, and runtime-bound operation context.
package agent

import (
	"net"
	"net/http"
	"net/url"

	toolfetch "github.com/davasorus/computah/internal/tools/fetch"
)

func validateFetchURL(raw string) (*url.URL, error) {
	return toolfetch.ValidateURL(raw)
}

func fetchIPAllowed(ip net.IP) bool {
	return toolfetch.IPAllowed(ip)
}

func fetchTransport() *http.Transport {
	return toolfetch.Transport()
}

func fetchClient() *http.Client {
	return toolfetch.Client()
}

func htmlToText(src string) string {
	return toolfetch.HTMLToText(src)
}
