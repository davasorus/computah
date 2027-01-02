package toolhandler

import (
	"context"
	"fmt"
	"strings"

	toolfetch "github.com/davasorus/computah/internal/tools/fetch"
)

const fetchResultLimit = 100 * 1024

// FetchResponse is the host's completed HTTP response. The host owns request
// construction, transport, redirects, and body reads.
type FetchResponse struct {
	Status      int
	ContentType string
	Body        []byte
	Err         error
}

// FetchOperations are the host-owned validation, approval, and network
// effects for fetch_url. The handler owns operation order and result shaping.
type FetchOperations interface {
	ResolveURL(raw string) (string, error)
	ApproveFetch(ctx context.Context, raw string) bool
	Fetch(ctx context.Context, raw string) FetchResponse
	ReportFetched(byteCount, status int)
}

// FetchHandler coordinates one fetch_url request. It has no approval,
// network, runtime, session, or presentation state.
type FetchHandler struct {
	ops FetchOperations
}

// NewFetchHandler returns a stateless fetch coordinator.
func NewFetchHandler(ops FetchOperations) FetchHandler {
	return FetchHandler{ops: ops}
}

// Fetch validates the destination, requests approval, delegates the HTTP
// operation, and formats the bounded result. The host owns all UI effects.
func (h FetchHandler) Fetch(a Args) string {
	raw := strings.TrimSpace(a.Str("url"))
	resolved, err := h.ops.ResolveURL(raw)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	raw = resolved
	if !h.ops.ApproveFetch(a.Context(), raw) {
		return "User declined to fetch this URL."
	}
	response := h.ops.Fetch(a.Context(), raw)
	if response.Err != nil {
		return "ERROR: " + response.Err.Error()
	}
	h.ops.ReportFetched(len(response.Body), response.Status)

	text := string(response.Body)
	truncated := ""
	if len(text) > fetchResultLimit {
		text = text[:fetchResultLimit]
		truncated = "\n...[truncated at 100KB]"
	}
	contentType := response.ContentType
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		text = toolfetch.HTMLToText(text)
	}
	return fmt.Sprintf("HTTP %d, %s\n\n%s%s", response.Status, contentType, text, truncated)
}
