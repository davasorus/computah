package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ChatErrorKind classifies why a chat request failed, so callers can decide
// whether a retry can succeed.
type ChatErrorKind int

const (
	ErrKindUnknown ChatErrorKind = iota
	ErrKindEncode
	ErrKindConnection
	ErrKindTimeout
	ErrKindClient
	ErrKindRateLimit
	ErrKindServer
	ErrKindStream
	ErrKindModel
	ErrKindMalformed
)

// ChatError is a classified chat failure.
type ChatError struct {
	Kind       ChatErrorKind
	Retryable  bool
	Status     int
	RetryAfter time.Duration
	Err        error
}

// RetryDelay returns the server-provided delay for this failure. A zero
// duration means that the caller should use its normal backoff.
func (e *ChatError) RetryDelay() time.Duration {
	if e == nil || e.RetryAfter <= 0 {
		return 0
	}
	return e.RetryAfter
}

func (e *ChatError) Error() string { return e.Err.Error() }
func (e *ChatError) Unwrap() error { return e.Err }

// Retryable reports whether the failure can succeed on another attempt.
// Unclassified errors stay retryable for compatibility with the original
// transport behavior.
func Retryable(err error) bool {
	var ce *ChatError
	if errors.As(err, &ce) {
		return ce.Retryable
	}
	return true
}

// Client is an authenticated OpenAI-compatible model client. HTTPClient is
// optional; nil uses DefaultHTTPClient.
type Client struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// DefaultHTTPClient has no overall wall-clock timeout. Local models can take
// many minutes to evaluate a prompt, and host suspend time must not kill a
// generation. Connection setup is bounded; turn cancellation stops streams.
var DefaultHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	},
}

// NewClient returns a model client for one base URL and credential.
func NewClient(baseURL, apiKey string) *Client {
	return &Client{BaseURL: baseURL, APIKey: apiKey, HTTPClient: DefaultHTTPClient}
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return DefaultHTTPClient
}

// SetAuth applies this client's credential to req.
func (c *Client) SetAuth(req *http.Request) {
	if c != nil {
		SetAuth(req, c.APIKey)
	}
}

// SetAuth applies a bearer token when one is configured. Empty credentials
// leave local unauthenticated servers untouched.
func SetAuth(req *http.Request, apiKey string) {
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
}

// Chat sends one streaming request and assembles the response. The onToken
// callback receives content deltas. Stream callbacks stay local to the
// request, so concurrent calls cannot overwrite each other's instrumentation.
func (c *Client) Chat(ctx context.Context, req Request, onToken func(string), cb StreamCallbacks) (Result, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Result{}, &ChatError{Kind: ErrKindEncode, Retryable: false, Err: err}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Result{}, &ChatError{Kind: ErrKindEncode, Retryable: false, Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.SetAuth(httpReq)

	result := Result{}
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		kind := ErrKindConnection
		if errors.Is(err, context.DeadlineExceeded) {
			kind = ErrKindTimeout
		}
		return result, &ChatError{Kind: kind, Retryable: true, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var msgErr error
		if json.Unmarshal(raw, &e) == nil && e.Error != nil {
			msgErr = fmt.Errorf("server: %s", e.Error.Message)
		} else {
			msgErr = fmt.Errorf("server returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		ce := &ChatError{
			Status:     resp.StatusCode,
			RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
			Err:        msgErr,
		}
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			ce.Kind, ce.Retryable = ErrKindRateLimit, true
		case resp.StatusCode >= 500:
			ce.Kind, ce.Retryable = ErrKindServer, true
		default:
			ce.Kind, ce.Retryable = ErrKindClient, false
		}
		return result, ce
	}

	msg, finish, think, err := ParseSSEWithCallbacks(resp.Body, onToken, cb)
	result.Message, result.Finish, result.Reasoning = msg, finish, think
	if err != nil {
		if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 && think.Chars > 0 {
			result.Message.Content = "(interrupted while reasoning; the model's last thoughts:)\n..." + think.Tail
		}
		switch {
		case errors.Is(err, ErrStreamModel):
			err = &ChatError{Kind: ErrKindModel, Retryable: false, Err: err}
		case errors.Is(err, ErrStreamMalformed):
			err = &ChatError{Kind: ErrKindMalformed, Retryable: false, Err: err}
		default:
			err = &ChatError{Kind: ErrKindStream, Retryable: true, Err: err}
		}
		return result, err
	}

	// A reasoning model can put its complete answer in the reasoning stream
	// and emit no content. Surface the tail instead of ending in silence.
	if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 && think.Chars > 0 {
		result.Message.Content = "(model produced only internal reasoning; its final thoughts:)\n..." + think.Tail
	}
	return result, nil
}
