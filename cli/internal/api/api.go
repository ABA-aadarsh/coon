// Package api is the typed HTTP client for the coon server's /api/v1 surface
// (plans/05-server-api.md, plans/07-cli-overview.md). It owns the request
// policy — 10s timeout, one retry for idempotent GETs, verbose logging with
// secrets redacted — and decodes the server's error envelope into typed errors
// the command layer maps to exit codes.
package api

import (
	"time"
)

// DefaultTimeout bounds every call, including a retry attempt.
const DefaultTimeout = 10 * time.Second

// OAuthPostTimeout bounds the OAuth callback POST, which is slower than every
// other call: server-side it chains two GitHub round-trips (code exchange,
// user fetch) before answering. 2026-12-16: raised from DefaultTimeout.
const OAuthPostTimeout = 20 * time.Second

// APIVersion is the only server API version this CLI speaks.
const APIVersion = "v1"
