// Package oauth implements the CLI side of the coon login flow: PKCE helpers,
// the loopback listener that captures GitHub's redirect, and per-OS browser
// launching (plans/09-cli-auth.md). It never reads the server registry — the
// command layer passes every value in through LoginConfig.
package oauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coon/cli/internal/api"
)

const (
	// DefaultPort 0 asks the OS for a free loopback port. GitHub ignores the
	// port of a registered loopback redirect URI, so one registration
	// (http://127.0.0.1/callback) covers every login (plans/09-cli-auth.md).
	DefaultPort = 0

	// DefaultTimeout bounds how long the login waits for the browser callback.
	DefaultTimeout = 5 * time.Minute
)

// Login errors callers can branch on with errors.Is.
var (
	// ErrOpenBrowser reports that the system browser could not be launched.
	// Callers should print the authorize URL and ask the user to open it.
	ErrOpenBrowser = errors.New("cannot open browser")
	// ErrStateMismatch reports a callback whose state does not match this login.
	ErrStateMismatch = errors.New("oauth state mismatch")
	// ErrUnexpectedPath reports a request to a path other than /callback.
	ErrUnexpectedPath = errors.New("unexpected request path on the loopback listener")
	// ErrMissingCode reports a /callback request carrying no authorization code.
	ErrMissingCode = errors.New("callback is missing the code parameter")
	// ErrTimeout reports that no usable callback arrived before the deadline.
	ErrTimeout = errors.New("timed out waiting for the browser callback")
)

// LoginConfig configures LoopbackLogin.
type LoginConfig struct {
	// BaseURL is the server origin, e.g. "https://coon.example.com". Required.
	BaseURL string
	// GitHubClientID is the public client id from GET /api/v1/config. Required.
	GitHubClientID string
	// Port is the loopback port. 0 binds an ephemeral port (the default).
	Port int
	// Timeout bounds the wait for the browser callback. 0 means DefaultTimeout.
	Timeout time.Duration
	// OpenBrowser opens the authorize URL. nil means OpenBrowser.
	//
	// Returning an error aborts the login and reports it wrapped with
	// ErrOpenBrowser as the caller provided; LoginResult.AuthURL still carries
	// the URL so it can be printed. To print the URL and keep waiting for a
	// manual open instead, wrap OpenBrowser, print, and return nil.
	OpenBrowser func(url string) error
	// Logf receives verbose HTTP lines. nil disables logging.
	Logf func(format string, args ...any)
}

// LoginResult is what the loopback flow captured. On success Code is set and
// must be exchanged with POST /api/v1/oauth/callback using State and Verifier.
// AuthURL and RedirectURI are always populated so the caller can print the URL
// when the browser could not be opened.
type LoginResult struct {
	// Code is the authorization code from GitHub. Empty on failure.
	Code string
	// State is the CSRF state this login started with.
	State string
	// Verifier is the PKCE code verifier; never written to disk or logged.
	Verifier string
	// AuthURL is the GitHub authorize URL the browser was pointed at.
	AuthURL string
	// RedirectURI is the registered loopback redirect URI.
	RedirectURI string
	// Listener is the loopback listener this login bound. LoopbackLogin closes
	// it before returning, on every path that got this far; it is exposed so
	// tests can verify the handle closed without dialing the freed port, which
	// another process may have rebound. Nil when the login failed before
	// binding (config, state, verifier or oauth-start errors).
	Listener net.Listener
}

// callbackOutcome is the handler's report to LoopbackLogin.
type callbackOutcome struct {
	code string
	err  error
}

// LoopbackLogin runs the authorization-code login up to (not including) the
// token exchange:
//
//  1. generate state and PKCE verifier/challenge;
//  2. bind 127.0.0.1 only (never 0.0.0.0);
//  3. register state, challenge and the loopback redirect with POST /oauth/start;
//  4. open the browser at the GitHub authorize URL;
//  5. serve exactly one request, which must be /callback;
//  6. return the code, state and verifier for OAuthCallback.
//
// The listener is closed before LoopbackLogin returns, on every path. A browser
// open failure aborts with ErrOpenBrowser wrapped as the caller provided, with
// the URL available in LoginResult.AuthURL.
func LoopbackLogin(cfg LoginConfig) (LoginResult, error) {
	if cfg.BaseURL == "" {
		return LoginResult{}, errors.New("login: server base URL is required")
	}
	if cfg.GitHubClientID == "" {
		return LoginResult{}, errors.New("login: github client id is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	openBrowser := cfg.OpenBrowser
	if openBrowser == nil {
		openBrowser = OpenBrowser
	}

	state, err := NewState()
	if err != nil {
		return LoginResult{}, err
	}
	verifier, err := NewVerifier()
	if err != nil {
		return LoginResult{}, err
	}
	challenge := Challenge(verifier)

	// Bind first: the redirect must carry the port the listener actually got.
	ln, err := listenLoopback(cfg.Port)
	if err != nil {
		return LoginResult{State: state, Verifier: verifier}, fmt.Errorf("listen on loopback: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirectURI := RedirectURI(port)

	result := LoginResult{
		State:       state,
		Verifier:    verifier,
		AuthURL:     AuthURL(cfg.GitHubClientID, port, state, challenge),
		RedirectURI: redirectURI,
		Listener:    ln,
	}

	client := api.NewClient(cfg.BaseURL)
	client.Logf = cfg.Logf
	if err := client.OAuthStart(context.Background(), state, challenge, redirectURI); err != nil {
		_ = ln.Close()
		return result, fmt.Errorf("register oauth start: %w", err)
	}

	outcome := make(chan callbackOutcome, 1)
	var delivered sync.Once
	finish := func(o callbackOutcome) {
		delivered.Do(func() { outcome <- o })
	}

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serveCallback(w, r, state, finish)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	if err := openBrowser(result.AuthURL); err != nil {
		return result, fmt.Errorf("open browser: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case o := <-outcome:
		shutdownLoopback(srv)
		if o.err != nil {
			return result, o.err
		}
		result.Code = o.code
		return result, nil
	case err := <-serveErr:
		return result, fmt.Errorf("loopback listener failed: %w", err)
	case <-timer.C:
		return result, fmt.Errorf("no callback within %s: %w", timeout, ErrTimeout)
	}
}

// serveCallback answers exactly one browser request and reports the outcome
// once. Every branch terminates the wait: the flow serves a single request.
func serveCallback(w http.ResponseWriter, r *http.Request, wantState string, finish func(callbackOutcome)) {
	if r.URL.Path != "/callback" {
		writePage(w, http.StatusNotFound, NotFoundPage())
		finish(callbackOutcome{err: ErrUnexpectedPath})
		return
	}
	q := r.URL.Query()
	if q.Get("state") != wantState {
		writePage(w, http.StatusBadRequest, StateMismatchPage())
		finish(callbackOutcome{err: ErrStateMismatch})
		return
	}
	code := q.Get("code")
	if code == "" {
		writePage(w, http.StatusBadRequest, ErrorPage("no authorization code was received, abort login"))
		finish(callbackOutcome{err: ErrMissingCode})
		return
	}
	writePage(w, http.StatusOK, SuccessPage())
	finish(callbackOutcome{code: code})
}

// listenLoopback binds 127.0.0.1 only — never 0.0.0.0 — so the callback is
// unreachable from other hosts. port 0 binds an ephemeral port.
func listenLoopback(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("127.0.0.1:%d: %w", port, err)
	}
	return ln, nil
}

// shutdownLoopback stops the listener gracefully so the page just written
// reaches the browser before the connection is torn down.
func shutdownLoopback(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
