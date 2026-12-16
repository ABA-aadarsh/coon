package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Error is a decoded server error envelope:
//
//	{"error": {"code": "...", "message": "...", "details": {...}}}
//
// HTTPStatus is the status the server actually sent. It is only used for
// responses that carried no envelope (or a code this package does not know);
// StatusCode prefers the stable code→status table.
type Error struct {
	// Code is the server error code, e.g. "CONFLICT". Empty when the response
	// body was not an envelope.
	Code string
	// Message is the server's short human sentence.
	Message string
	// Details is the endpoint-specific object, when present.
	Details json.RawMessage
	// HTTPStatus is the raw HTTP status code of the response.
	HTTPStatus int
}

// Error implements error. Details are deliberately omitted: they are for
// programmatic use and may be verbose.
func (e *Error) Error() string {
	if e.Code != "" {
		if e.Message != "" {
			return e.Code + ": " + e.Message
		}
		return e.Code
	}
	if e.HTTPStatus != 0 {
		return fmt.Sprintf("server returned HTTP %d", e.HTTPStatus)
	}
	return "server error"
}

// StatusCode returns the HTTP status this error stands for, per the error code
// table in plans/01-standards.md. Unknown codes and envelope-less responses
// fall back to the status the server sent.
func (e *Error) StatusCode() int {
	switch e.Code {
	case "UNAUTHORIZED":
		return http.StatusUnauthorized
	case "FORBIDDEN", "SLOT_NOT_FOUND", "ACCOUNT_MISMATCH":
		return http.StatusForbidden
	case "VALIDATION":
		return http.StatusUnprocessableEntity
	case "NOT_FOUND":
		return http.StatusNotFound
	case "CONFLICT":
		return http.StatusConflict
	case "RATE_LIMITED":
		return http.StatusTooManyRequests
	case "OAUTH_FAILED", "BAD_STATE":
		return http.StatusBadRequest
	case "SERVER_ERROR":
		return http.StatusInternalServerError
	}
	if e.HTTPStatus != 0 {
		return e.HTTPStatus
	}
	return http.StatusInternalServerError
}

// UnauthorizedError reports a 401 from the server: the session token is
// missing, invalid or expired. It wraps the decoded *Error, so callers can read
// Code/Message/Details through errors.As and treat this type as the "re-run
// coon login" signal.
type UnauthorizedError struct {
	// Err is the decoded envelope (never nil when returned by this package).
	Err *Error
}

// Error implements error.
func (e *UnauthorizedError) Error() string {
	if e.Err == nil {
		return "UNAUTHORIZED"
	}
	return e.Err.Error()
}

// Unwrap exposes the underlying *Error to errors.As/errors.Is.
func (e *UnauthorizedError) Unwrap() error { return e.Err }

// VersionMismatchError reports that the server speaks a different API version
// than this CLI. GetConfig returns it before any other call is made.
type VersionMismatchError struct {
	// Found is the apiVersion the server reported.
	Found string
}

// Error implements error.
func (e *VersionMismatchError) Error() string {
	return fmt.Sprintf("server api version %s unsupported, upgrade coon", e.Found)
}

// errorEnvelope is the wire shape of a >=400 response body.
type errorEnvelope struct {
	Error struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	} `json:"error"`
}

// maxErrorBody caps how much of an error response we read. Envelopes are small;
// the cap stops a hostile or broken server from making us buffer megabytes.
const maxErrorBody = 64 << 10

// decodeError turns a >=400 response into an *Error. A body that is not an
// envelope yields an error carrying only the HTTP status — the response body is
// never echoed into the message.
func decodeError(resp *http.Response) *Error {
	apiErr := &Error{HTTPStatus: resp.StatusCode}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return apiErr
	}
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return apiErr
	}
	if env.Error.Code == "" {
		return apiErr
	}
	apiErr.Code = env.Error.Code
	apiErr.Message = env.Error.Message
	apiErr.Details = env.Error.Details
	return apiErr
}
