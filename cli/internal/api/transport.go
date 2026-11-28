package api

import (
	"context"
	"errors"
	"io"
	"net/http"
)

// retryTransport retries an idempotent GET exactly once after a 5xx response or
// a transport error. Writes are never retried: a replayed PUT could double-apply
// a CAS write, and the CLI contract forbids it (plans/07-cli-overview.md).
type retryTransport struct {
	base http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if req.Method != http.MethodGet {
		return resp, err
	}
	if err != nil {
		// A cancelled or timed-out request is not retried: the caller's budget
		// is gone, and a second attempt would only delay the error.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if req.Body != nil && req.Body != http.NoBody {
			return nil, err
		}
		return t.base.RoundTrip(req.Clone(req.Context()))
	}
	if resp.StatusCode < 500 {
		return resp, nil
	}
	// Drain the error body so the connection can be reused, then retry once.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
	_ = resp.Body.Close()
	return t.base.RoundTrip(req.Clone(req.Context()))
}
