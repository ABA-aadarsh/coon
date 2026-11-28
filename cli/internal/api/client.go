package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is a typed client for one coon server.
//
// Callers set Token (from the session file) and Logf (--verbose) after
// NewClient; both are optional. HTTP may be swapped in tests.
type Client struct {
	// BaseURL is the server origin, e.g. "https://coon.example.com".
	BaseURL string
	// Token is the session token sent as a bearer credential. Empty means no
	// Authorization header is sent (public endpoints).
	Token string
	// HTTP is the underlying client. NewClient installs the 10s timeout and
	// retry policy; nil falls back to a fresh one.
	HTTP *http.Client
	// Logf receives verbose HTTP request lines. nil disables logging.
	Logf func(format string, args ...any)
}

// NewClient returns a client for baseURL with the 10s timeout and the
// GET-only, single-retry policy.
func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL: baseURL,
		HTTP: &http.Client{
			Timeout:   DefaultTimeout,
			Transport: &retryTransport{base: http.DefaultTransport},
		},
	}
}

// Do performs one request and decodes the response.
//
// path is appended to BaseURL and must start with "/". A non-nil body is JSON
// encoded. A 2xx response is JSON decoded into out unless out is nil. A >=400
// response returns a typed error: *Error for every envelope, wrapped in
// *UnauthorizedError on 401. Every returned error is wrapped with
// "METHOD path" for context.
func (c *Client) Do(ctx context.Context, method, path string, body any, out any) error {
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s %s: encode request body: %w", method, path, err)
		}
		payload = encoded
	}

	endpoint := strings.TrimRight(c.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%s %s: build request: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	start := time.Now()
	resp, err := c.httpClient().Do(req)
	elapsed := time.Since(start)
	if err != nil {
		c.logf("%s %s → error (%dms)%s", method, path, elapsed.Milliseconds(), c.logAuth())
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	c.logf("%s %s → %d (%dms)%s%s", method, path, resp.StatusCode, elapsed.Milliseconds(), c.logAuth(), logBody(payload))

	if resp.StatusCode >= 400 {
		apiErr := decodeError(resp)
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%s %s: %w", method, path, &UnauthorizedError{Err: apiErr})
		}
		return fmt.Errorf("%s %s: %w", method, path, apiErr)
	}

	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		// A 2xx with an empty body is legal for endpoints that callers decode
		// nothing from; anything else is a protocol error.
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}
	return nil
}

// httpClient returns the configured client, or a safe default for a zero-value
// Client.
func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{
		Timeout:   DefaultTimeout,
		Transport: &retryTransport{base: http.DefaultTransport},
	}
}

// logf reports a verbose line when a logger is configured.
func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// logBody renders the verbose body suffix: nothing without a body, otherwise the
// redacted summary.
func logBody(payload []byte) string {
	summary := bodySummary(payload)
	if summary == "" {
		return ""
	}
	return " body=" + summary
}

// logAuth renders the verbose credential suffix. The token value never appears:
// it is always reported as "Bearer redacted" (plans/07-cli-overview.md).
func (c *Client) logAuth() string {
	if c.Token == "" {
		return ""
	}
	return " authorization=Bearer redacted"
}
