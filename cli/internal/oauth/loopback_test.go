package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
)

// oauthStartPayload is what the fake server sees on POST /api/v1/oauth/start.
type oauthStartPayload struct {
	State         string `json:"state"`
	CodeChallenge string `json:"codeChallenge"`
	RedirectURI   string `json:"redirectUri"`
}

// newStartServer serves POST /api/v1/oauth/start and reports each decoded body.
func newStartServer(t *testing.T) (*httptest.Server, <-chan oauthStartPayload) {
	t.Helper()
	payloads := make(chan oauthStartPayload, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/oauth/start" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload oauthStartPayload
		_ = json.NewDecoder(r.Body).Decode(&payload)
		payloads <- payload
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv, payloads
}

// browserCall records the callback page the fake browser received.
type browserCall struct {
	authURL string
	status  int
	body    string
}

// fakeBrowser returns an OpenBrowser func that requests the loopback listener
// named by the authorize URL's redirect_uri. path overrides the request path
// ("" keeps /callback) and query builds the raw query string from the authorize
// URL's values, so a test can send a wrong state or no code.
func fakeBrowser(t *testing.T, path string, query func(auth url.Values) string) (func(string) error, func() browserCall) {
	t.Helper()
	var result browserCall
	open := func(rawURL string) error {
		u, err := url.Parse(rawURL)
		if err != nil {
			return err
		}
		values := u.Query()
		target, err := url.Parse(values.Get("redirect_uri"))
		if err != nil {
			return err
		}
		if path != "" {
			target.Path = path
		}
		target.RawQuery = query(values)
		resp, err := http.Get(target.String())
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		result = browserCall{authURL: rawURL, status: resp.StatusCode, body: string(body)}
		return nil
	}
	return open, func() browserCall { return result }
}

// assertListenerClosed fails when the login's loopback listener is still open.
// It probes the handle itself: Accept on a closed net.Listener returns at once,
// while a leaked one blocks. Dialing the freed port cannot distinguish a leaked
// listener from another process that rebound the same ephemeral port — `go test`
// runs package test binaries in parallel, so that happens for real.
func assertListenerClosed(t *testing.T, ln net.Listener) {
	t.Helper()
	if ln == nil {
		t.Fatal("login result carries no listener to check")
	}
	done := make(chan error, 1)
	go func() {
		_, err := ln.Accept()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("listener still accepting")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("listener still open (not closed)")
	}
}

func TestLoopbackLoginSuccess(t *testing.T) {
	srv, starts := newStartServer(t)
	open, call := fakeBrowser(t, "", func(auth url.Values) string {
		return "code=the-code&state=" + url.QueryEscape(auth.Get("state"))
	})

	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if err != nil {
		t.Fatalf("LoopbackLogin: %v", err)
	}

	start := <-starts
	if start.State != res.State {
		t.Errorf("registered state = %q, login state = %q", start.State, res.State)
	}
	if start.CodeChallenge != Challenge(res.Verifier) {
		t.Errorf("registered challenge = %q, want %q", start.CodeChallenge, Challenge(res.Verifier))
	}
	if start.RedirectURI != res.RedirectURI {
		t.Errorf("registered redirect = %q, result reports %q", start.RedirectURI, res.RedirectURI)
	}
	if res.Code != "the-code" {
		t.Errorf("Code = %q, want the-code", res.Code)
	}

	got := call()
	if got.authURL != res.AuthURL {
		t.Errorf("browser saw %q, result reports %q", got.authURL, res.AuthURL)
	}
	authURL, err := url.Parse(got.authURL)
	if err != nil {
		t.Fatalf("parse authorize URL: %v", err)
	}
	params := authURL.Query()
	wantParams := map[string]string{
		"client_id":             "cid",
		"redirect_uri":          res.RedirectURI,
		"scope":                 "read:user user:email",
		"state":                 res.State,
		"code_challenge":        Challenge(res.Verifier),
		"code_challenge_method": "S256",
	}
	for key, want := range wantParams {
		if value := params.Get(key); value != want {
			t.Errorf("authorize URL %s = %q, want %q", key, value, want)
		}
	}
	if got.status != http.StatusOK {
		t.Errorf("callback status = %d, want 200", got.status)
	}
	if !strings.Contains(got.body, "Login complete. You can close this window and return to your terminal.") {
		t.Errorf("callback page is not the success page:\n%s", got.body)
	}

	redirect, err := url.Parse(res.RedirectURI)
	if err != nil {
		t.Fatalf("parse redirect URI: %v", err)
	}
	host, port, err := net.SplitHostPort(redirect.Host)
	if err != nil {
		t.Fatalf("split redirect host: %v", err)
	}
	if host != "127.0.0.1" {
		t.Errorf("redirect host = %q, want 127.0.0.1", host)
	}
	if port == "" || port == "0" {
		t.Errorf("redirect port = %q, want the bound ephemeral port", port)
	}

	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginStateMismatch(t *testing.T) {
	srv, _ := newStartServer(t)
	open, call := fakeBrowser(t, "", func(url.Values) string {
		return "code=the-code&state=not-the-state"
	})

	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if !errors.Is(err, ErrStateMismatch) {
		t.Fatalf("want ErrStateMismatch, got %v", err)
	}
	got := call()
	if got.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", got.status)
	}
	if !strings.Contains(got.body, "state mismatch, abort login") {
		t.Errorf("page does not report the state mismatch:\n%s", got.body)
	}
	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginWrongPath(t *testing.T) {
	srv, _ := newStartServer(t)
	open, call := fakeBrowser(t, "/nope", func(url.Values) string { return "" })

	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if !errors.Is(err, ErrUnexpectedPath) {
		t.Fatalf("want ErrUnexpectedPath, got %v", err)
	}
	got := call()
	if got.status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", got.status)
	}
	if !strings.Contains(strings.ToLower(got.body), "not found") {
		t.Errorf("page is not the 404 page:\n%s", got.body)
	}
	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginMissingCode(t *testing.T) {
	srv, _ := newStartServer(t)
	open, call := fakeBrowser(t, "", func(auth url.Values) string {
		return "state=" + url.QueryEscape(auth.Get("state"))
	})

	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if !errors.Is(err, ErrMissingCode) {
		t.Fatalf("want ErrMissingCode, got %v", err)
	}
	if got := call(); got.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", got.status)
	}
	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginTimeout(t *testing.T) {
	srv, _ := newStartServer(t)
	open := func(string) error { return nil }

	started := time.Now()
	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        200 * time.Millisecond,
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("timeout took %s, want about 200ms", elapsed)
	}
	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginBrowserFailure(t *testing.T) {
	srv, _ := newStartServer(t)
	open := func(string) error { return fmt.Errorf("%w: no display", ErrOpenBrowser) }

	res, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if !errors.Is(err, ErrOpenBrowser) {
		t.Fatalf("want ErrOpenBrowser, got %v", err)
	}
	if !strings.Contains(res.AuthURL, "client_id=cid") {
		t.Errorf("AuthURL %q does not carry the client id", res.AuthURL)
	}
	assertListenerClosed(t, res.Listener)
}

func TestLoopbackLoginPortBusy(t *testing.T) {
	blocker, err := listenLoopback(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = blocker.Close() }()
	port := blocker.Addr().(*net.TCPAddr).Port

	srv, _ := newStartServer(t)
	opened := false
	open := func(string) error { opened = true; return nil }

	_, err = LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		Port:           port,
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	if err == nil {
		t.Fatalf("want a bind error for the busy port %d", port)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Errorf("error %q does not name the busy address", err)
	}
	if opened {
		t.Error("browser was opened despite the bind failure")
	}
}

func TestLoopbackLoginStartErrorIsTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"BAD_STATE","message":"state rejected"}}`)
	}))
	t.Cleanup(srv.Close)

	opened := false
	open := func(string) error { opened = true; return nil }

	_, err := LoopbackLogin(LoginConfig{
		BaseURL:        srv.URL,
		GitHubClientID: "cid",
		OpenBrowser:    open,
		Timeout:        10 * time.Second,
	})
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("want the typed api error, got %v", err)
	}
	if apiErr.Code != "BAD_STATE" || apiErr.StatusCode() != http.StatusBadRequest {
		t.Errorf("error = %s (%d)", apiErr.Code, apiErr.StatusCode())
	}
	if opened {
		t.Error("browser was opened despite a failed oauth start")
	}
}

func TestLoopbackLoginRequiresConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  LoginConfig
	}{
		{"no base url", LoginConfig{GitHubClientID: "cid"}},
		{"no client id", LoginConfig{BaseURL: "http://127.0.0.1:1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoopbackLogin(tc.cfg); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestListenLoopbackBindsLoopbackOnly(t *testing.T) {
	ln, err := listenLoopback(0)
	if err != nil {
		t.Fatalf("listenLoopback: %v", err)
	}
	defer func() { _ = ln.Close() }()

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("address type = %T, want *net.TCPAddr", ln.Addr())
	}
	if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("bound IP = %s, want 127.0.0.1", addr.IP)
	}
	if addr.IP.IsUnspecified() {
		t.Error("listener bound 0.0.0.0; the callback would be reachable from other hosts")
	}
	if !strings.HasPrefix(addr.String(), "127.0.0.1:") {
		t.Errorf("bound address = %s, want a 127.0.0.1 address", addr)
	}
}
