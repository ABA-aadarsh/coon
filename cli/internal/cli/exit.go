package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
	"github.com/coon/cli/internal/project"
)

// ExitCode is a process exit status. The values are a stable contract with
// scripts and CI (plans/07-cli-overview.md) — never renumber them.
type ExitCode int

const (
	// ExitOK means the command succeeded.
	ExitOK ExitCode = 0
	// ExitFailure means a config, usage or internal error.
	ExitFailure ExitCode = 1
	// ExitAuth means not logged in or the session expired.
	ExitAuth ExitCode = 2
	// ExitForbidden means the caller lacks the required scope or admin role.
	ExitForbidden ExitCode = 3
	// ExitConflict means a write was rejected by the server's revision CAS.
	ExitConflict ExitCode = 4
	// ExitNetwork means the server was unreachable or returned a server error.
	ExitNetwork ExitCode = 5
)

// ExitError attaches a stable exit code to an error. Commands wrap their
// errors with WithExitCode so main can map them without inspecting messages.
type ExitError struct {
	Code ExitCode
	Err  error
	// Cause is the original error before failure() reshaped it into a plain
	// user message; nil when no reshaping happened. Diagnostics (the local
	// error log) read it to recover structured details — e.g. the server's
	// stable error code — that the flattened message no longer carries.
	Cause error
}

// Error implements error.
func (e *ExitError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *ExitError) Unwrap() error { return e.Err }

// WithExitCode wraps err so that ExitCodeFor reports code. A nil err returns
// nil, and a non-nil code on an error that already carries one is ignored.
func WithExitCode(code ExitCode, err error) error {
	if err == nil {
		return nil
	}
	return &ExitError{Code: code, Err: err}
}

// ExitCodeFor maps err to its exit code per the stable contract in
// plans/07-cli-overview.md:
//
//	0 success
//	1 config / usage / internal error (bad .coon, unknown server, IO failure)
//	2 not logged in or session expired
//	3 forbidden (no scope, not admin, slot errors)
//	4 conflict (revision CAS)
//	5 network or server error (unreachable, 5xx, bad apiVersion)
//
// An explicit *ExitError always wins; otherwise the error chain's type decides.
func ExitCodeFor(err error) ExitCode {
	if err == nil {
		return ExitOK
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}

	var mismatch *api.VersionMismatchError
	if errors.As(err, &mismatch) {
		return ExitNetwork
	}
	var unauthorized *api.UnauthorizedError
	if errors.As(err, &unauthorized) {
		return ExitAuth
	}
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		return exitCodeForAPIError(apiErr)
	}

	// Local config and project-file problems are usage/config errors.
	if isConfigOrProjectError(err) {
		return ExitFailure
	}
	if isNetworkError(err) {
		return ExitNetwork
	}
	return ExitFailure
}

// exitCodeForAPIError maps one decoded server error envelope.
func exitCodeForAPIError(e *api.Error) ExitCode {
	switch e.Code {
	case "UNAUTHORIZED":
		return ExitAuth
	case "FORBIDDEN", "SLOT_NOT_FOUND", "ACCOUNT_MISMATCH":
		return ExitForbidden
	case "CONFLICT":
		return ExitConflict
	case "SERVER_ERROR":
		return ExitNetwork
	case "NOT_FOUND", "VALIDATION", "BAD_STATE", "OAUTH_FAILED", "RATE_LIMITED":
		return ExitFailure
	}
	// No envelope, or a code this CLI does not know: classify by HTTP status.
	switch status := e.StatusCode(); {
	case status == http.StatusUnauthorized:
		return ExitAuth
	case status == http.StatusForbidden:
		return ExitForbidden
	case status == http.StatusConflict:
		return ExitConflict
	case status >= http.StatusInternalServerError:
		return ExitNetwork
	default:
		return ExitFailure
	}
}

// isConfigOrProjectError reports errors the CLI itself produced from the
// registry or a project file (always exit 1; never repaired or reset).
func isConfigOrProjectError(err error) bool {
	for _, target := range []error{
		config.ErrConfigInvalid,
		config.ErrServerNotFound,
		config.ErrNoServer,
		project.ErrNotInProject,
		project.ErrAlreadyInProject,
		project.ErrInvalidConfig,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// isNetworkError reports transport-level failures (dial, timeout, reset) and
// deadline expiry, which the contract treats as exit 5.
func isNetworkError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
