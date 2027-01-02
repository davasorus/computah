package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxFetchOperations keeps destination validation, approval, guarded
// transport, terminal output, and operation timeouts in the agent. The
// handler owns request coordination and result shaping.
type sandboxFetchOperations struct{}

func (sandboxFetchOperations) ResolveURL(raw string) (string, error) {
	u, err := validateFetchURL(raw)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (sandboxFetchOperations) ApproveFetch(ctx context.Context, raw string) bool {
	if assumeYes {
		emitLineC(cDim, "  🌐 "+core.LogSafe(raw)+" (auto-approved: -yes)")
		return true
	}
	emitLineC(cCyan, "  🌐 "+core.LogSafe(raw))
	notifyApproval("fetch " + raw)
	if RuntimeFromContext(ctx).Approvals().requestWithoutAlways(raw, "fetch") == approveDeny {
		emitLine("    (declined)")
		return false
	}
	return true
}

func (sandboxFetchOperations) Fetch(ctx context.Context, raw string) toolhandler.FetchResponse {
	ctx, cancel := operationContextFrom(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return toolhandler.FetchResponse{Err: err}
	}
	req.Header.Set("User-Agent", "agent-cli/1.0")
	resp, err := fetchClient().Do(req)
	if err != nil {
		return toolhandler.FetchResponse{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = 100 * 1024
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return toolhandler.FetchResponse{
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Body:        body,
	}
}

func (sandboxFetchOperations) ReportFetched(byteCount, status int) {
	emitLineC(cDim, fmt.Sprintf("    (fetched %d bytes, HTTP %d)", byteCount, status))
}

func toolFetchURL(a toolArgs) string {
	h := toolhandler.NewFetchHandler(sandboxFetchOperations{})
	return h.Fetch(a)
}
