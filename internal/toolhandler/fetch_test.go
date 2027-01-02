package toolhandler

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeFetchOperations struct {
	resolved       string
	resolveErr     error
	approved       bool
	response       FetchResponse
	calls          []string
	ctx            context.Context
	resolvedInput  string
	approvedURL    string
	fetchedURL     string
	reportedBytes  int
	reportedStatus int
}

func (f *fakeFetchOperations) ResolveURL(raw string) (string, error) {
	f.calls = append(f.calls, "resolve")
	f.resolvedInput = raw
	return f.resolved, f.resolveErr
}

func (f *fakeFetchOperations) ApproveFetch(ctx context.Context, raw string) bool {
	f.calls = append(f.calls, "approve")
	f.ctx = ctx
	f.approvedURL = raw
	return f.approved
}

func (f *fakeFetchOperations) Fetch(ctx context.Context, raw string) FetchResponse {
	f.calls = append(f.calls, "fetch")
	f.ctx = ctx
	f.fetchedURL = raw
	return f.response
}

func (f *fakeFetchOperations) ReportFetched(byteCount, status int) {
	f.calls = append(f.calls, "report")
	f.reportedBytes = byteCount
	f.reportedStatus = status
}

func TestFetchHandlerDelegatesApprovedRequest(t *testing.T) {
	ops := &fakeFetchOperations{
		resolved: "https://example.com/docs",
		approved: true,
		response: FetchResponse{
			Status:      200,
			ContentType: "text/plain",
			Body:        []byte("hello"),
		},
	}
	h := NewFetchHandler(ops)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")

	got := h.Fetch(todoArgs{fakeArgs: fakeArgs{"url": "  https://example.com/docs  "}, ctx: ctx})
	want := "HTTP 200, text/plain\n\nhello"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if strings.Join(ops.calls, "|") != "resolve|approve|fetch|report" {
		t.Fatalf("calls = %v", ops.calls)
	}
	if ops.resolvedInput != "https://example.com/docs" {
		t.Fatalf("resolve input = %q", ops.resolvedInput)
	}
	if ops.approvedURL != ops.resolved || ops.fetchedURL != ops.resolved {
		t.Fatalf("resolved URL not propagated: approve=%q fetch=%q", ops.approvedURL, ops.fetchedURL)
	}
	if ops.ctx != ctx {
		t.Fatal("approval and fetch did not receive the turn context")
	}
	if ops.reportedBytes != 5 || ops.reportedStatus != 200 {
		t.Fatalf("report = %d bytes, HTTP %d", ops.reportedBytes, ops.reportedStatus)
	}
}

func TestFetchHandlerResolveFailure(t *testing.T) {
	ops := &fakeFetchOperations{resolveErr: errors.New("fetch_url: only http and https are allowed")}
	h := NewFetchHandler(ops)

	got := h.Fetch(fakeArgs{"url": "file:///etc/passwd"})
	if got != "ERROR: fetch_url: only http and https are allowed" {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "resolve" {
		t.Fatalf("resolve failure must stop the operation: %v", ops.calls)
	}
}

func TestFetchHandlerDeclined(t *testing.T) {
	ops := &fakeFetchOperations{resolved: "https://example.com", approved: false}
	h := NewFetchHandler(ops)

	got := h.Fetch(fakeArgs{"url": "https://example.com"})
	if got != "User declined to fetch this URL." {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "resolve|approve" {
		t.Fatalf("declined fetch must not run: %v", ops.calls)
	}
}

func TestFetchHandlerFetchFailure(t *testing.T) {
	ops := &fakeFetchOperations{
		resolved: "https://example.com",
		approved: true,
		response: FetchResponse{Err: errors.New("network unreachable")},
	}
	h := NewFetchHandler(ops)

	got := h.Fetch(fakeArgs{"url": "https://example.com"})
	if got != "ERROR: network unreachable" {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "resolve|approve|fetch" {
		t.Fatalf("failed fetch must not report completion: %v", ops.calls)
	}
}

func TestFetchHandlerHTMLAndTruncation(t *testing.T) {
	body := []byte("<html><head><title>ignored</title></head><body><h1>Hello</h1><script>alert(1)</script></body></html>")
	ops := &fakeFetchOperations{
		resolved: "https://example.com",
		approved: true,
		response: FetchResponse{
			Status:      200,
			ContentType: "text/html; charset=utf-8",
			Body:        body,
		},
	}
	h := NewFetchHandler(ops)

	got := h.Fetch(fakeArgs{"url": "https://example.com"})
	if !strings.HasPrefix(got, "HTTP 200, text/html; charset=utf-8\n\n") {
		t.Fatalf("header = %q", got)
	}
	if !strings.Contains(got, "Hello") || strings.Contains(got, "alert") || strings.Contains(got, "ignored") {
		t.Fatalf("HTML conversion mismatch: %q", got)
	}
	if ops.reportedBytes != len(body) {
		t.Fatalf("reported bytes = %d, want %d", ops.reportedBytes, len(body))
	}
}

func TestFetchHandlerTruncatesAt100KiB(t *testing.T) {
	body := []byte(strings.Repeat("a", fetchResultLimit+1))
	ops := &fakeFetchOperations{
		resolved: "https://example.com",
		approved: true,
		response: FetchResponse{
			Status:      200,
			ContentType: "application/octet-stream",
			Body:        body,
		},
	}
	h := NewFetchHandler(ops)

	got := h.Fetch(fakeArgs{"url": "https://example.com"})
	want := "HTTP 200, application/octet-stream\n\n" + strings.Repeat("a", fetchResultLimit) + "\n...[truncated at 100KB]"
	if got != want {
		t.Fatalf("truncated result length = %d, want %d", len(got), len(want))
	}
	if ops.reportedBytes != fetchResultLimit+1 {
		t.Fatalf("reported bytes = %d, want %d", ops.reportedBytes, fetchResultLimit+1)
	}
}
