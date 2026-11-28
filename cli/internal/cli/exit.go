package cli

import "errors"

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
}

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

// ExitCodeFor maps err to its exit code: nil is success, an ExitError reports
// its own code, anything else is a usage/config/internal error.
func ExitCodeFor(err error) ExitCode {
	if err == nil {
		return ExitOK
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	return ExitFailure
}
