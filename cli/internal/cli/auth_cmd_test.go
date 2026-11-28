package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
	"github.com/coon/cli/internal/oauth"
)

// fakeBrowser answers the loopback listener like a real browser: it requests the
// authorize URL's redirect_uri with the authorize state and a fixed code.
// stateOverride replaces the state, which drives the state-mismatch branch.
func fakeBrowser(t *testing.T, code, stateOverride string) func(string) error {
	t.Helper()
	return func(rawURL string) error {
		auth, err := url.Parse(rawURL)
		if err != nil {
			return err
		}
		redirect, err := url.Parse(auth.Query().Get("redirect_uri"))
		if err != nil {
			return err
		}
		state := auth.Query().Get("state")
		if stateOverride != "" {
			state = stateOverride
		}
		query := redirect.Query()
		query.Set("code", code)
		query.Set("state", state)
		redirect.RawQuery = query.Encode()

		resp, err := http.Get(redirect.String())
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
}

// newLoginServer serves the public config and oauth endpoints. The callback
// handler decides the token-exchange outcome for the test.
func newLoginServer(t *testing.T, apiVersion string, callback http.HandlerFunc) (*httptest.Server, <-chan map[string]any, <-chan map[string]any) {
	t.Helper()
	starts := make(chan map[string]any, 1)
	callbacks := make(chan map[string]any, 1)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(fmt.Sprintf(
			`{"serverName":"test","apiVersion":%q,"googleClientId":"cid"}`, apiVersion)),
		"POST /api/v1/oauth/start": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			decodeBody(t, r, &body)
			starts <- body
			jsonHandler(`{"ok":true}`)(w, r)
		},
		"POST /api/v1/oauth/callback": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			decodeBody(t, r, &body)
			callbacks <- body
			callback(w, r)
		},
	})
	return srv, starts, callbacks
}

func TestLoginHappyPath(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	expiresAt := time.Now().Add(time.Hour).UnixMilli()
	body := fmt.Sprintf(
		`{"token":"tok-abc","expiresAt":%d,"user":{"id":"u1","email":"a@b.com","role":"user"}}`, expiresAt)
	srv, starts, callbacks := newLoginServer(t, "v1", jsonHandler(body))
	registerServer(t, "home", srv.URL)
	stubBrowser(t, fakeBrowser(t, "the-code", ""))

	stdout, stderr, code := run(t, "login", "--port", "0", "--verbose")
	if code != ExitOK {
		t.Fatalf("login exit = %d, want 0 (stderr: %s)", code, stderr)
	}
	if want := "logged in as a@b.com (user)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	sess, err := LoadSession("home")
	if err != nil || sess == nil {
		t.Fatalf("session not saved: %v", err)
	}
	if sess.Token != "tok-abc" || sess.ExpiresAt != expiresAt || sess.User.Email != "a@b.com" || sess.User.Role != "user" {
		t.Errorf("session = %+v", sess)
	}

	start := <-starts
	callback := <-callbacks
	if start["state"] != callback["state"] {
		t.Errorf("registered state %v, callback state %v", start["state"], callback["state"])
	}
	if callback["code"] != "the-code" {
		t.Errorf("callback code = %v, want the-code", callback["code"])
	}
	verifier, _ := callback["codeVerifier"].(string)
	if len(verifier) != 43 {
		t.Errorf("codeVerifier length = %d, want 43", len(verifier))
	}
	if start["codeChallenge"] != oauth.Challenge(verifier) {
		t.Errorf("registered challenge %v does not match the verifier", start["codeChallenge"])
	}

	// --verbose prints request lines but never the token (plans/09).
	if !strings.Contains(stderr, "POST /api/v1/oauth/start → 200") {
		t.Errorf("verbose stderr has no request line:\n%s", stderr)
	}
	if strings.Contains(stderr, "tok-abc") {
		t.Errorf("verbose stderr leaks the token:\n%s", stderr)
	}
}

func TestLoginSlotErrors(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		wantMsg  string
		httpStat int
	}{
		{name: "slot not found", code: "SLOT_NOT_FOUND", httpStat: http.StatusForbidden, wantMsg: "no slot for this google account on this server"},
		{name: "sub mismatch", code: "SUB_MISMATCH", httpStat: http.StatusForbidden, wantMsg: "account mismatch — ask the admin to reset your slot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			noProject(t)
			srv, _, _ := newLoginServer(t, "v1", envelopeHandler(tt.httpStat, tt.code, "rejected"))
			registerServer(t, "home", srv.URL)
			stubBrowser(t, fakeBrowser(t, "the-code", ""))

			_, stderr, code := run(t, "login", "--port", "0")
			if code != ExitForbidden {
				t.Errorf("exit = %d, want %d (stderr: %s)", code, ExitForbidden, stderr)
			}
			if !strings.Contains(stderr, tt.wantMsg) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantMsg)
			}
			if sess, _ := LoadSession("home"); sess != nil {
				t.Errorf("failed login saved a session: %+v", sess)
			}
		})
	}
}

func TestLoginConfigFailures(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		isolateConfig(t)
		noProject(t)
		srv := newTestServer(t, map[string]http.HandlerFunc{
			"GET /api/v1/config": envelopeHandler(http.StatusInternalServerError, "SERVER_ERROR", "boom"),
		})
		registerServer(t, "home", srv.URL)

		_, stderr, code := run(t, "login", "--port", "0")
		if code != ExitNetwork {
			t.Errorf("exit = %d, want %d", code, ExitNetwork)
		}
		if !strings.Contains(stderr, "SERVER_ERROR") {
			t.Errorf("stderr = %q, want the server error code", stderr)
		}
	})

	t.Run("version mismatch", func(t *testing.T) {
		isolateConfig(t)
		noProject(t)
		srv, _, _ := newLoginServer(t, "v2", jsonHandler(`{}`))
		registerServer(t, "home", srv.URL)

		_, stderr, code := run(t, "login", "--port", "0")
		if code != ExitNetwork {
			t.Errorf("exit = %d, want %d", code, ExitNetwork)
		}
		if !strings.Contains(stderr, "server api version v2 unsupported, upgrade coon") {
			t.Errorf("stderr = %q, want the upgrade hint", stderr)
		}
	})
}

func TestLoginStateMismatch(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	srv, _, _ := newLoginServer(t, "v1", jsonHandler(`{}`))
	registerServer(t, "home", srv.URL)
	stubBrowser(t, fakeBrowser(t, "the-code", "forged-state"))

	_, stderr, code := run(t, "login", "--port", "0")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "state mismatch, abort login") {
		t.Errorf("stderr = %q, want the state mismatch message", stderr)
	}
}

func TestLoginNoServerConfigured(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	_, stderr, code := run(t, "login", "--port", "0")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "no server specified") {
		t.Errorf("stderr = %q, want the no-server message", stderr)
	}
}

func TestBrowserOpenerPrintsURLOnFailure(t *testing.T) {
	stubBrowser(t, func(string) error { return errors.New("no display") })
	var out strings.Builder
	root := NewRootCmd()
	root.SetOut(&out)

	open := browserOpener(root)
	if err := open("https://accounts.google.com/o/oauth2/v2/auth?x=1"); err != nil {
		t.Fatalf("browserOpener = %v, want nil so the listener keeps waiting", err)
	}
	for _, want := range []string{"open it manually", "https://accounts.google.com/o/oauth2/v2/auth?x=1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
}

func TestWhoamiNotLoggedIn(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")

	_, stderr, code := run(t, "whoami")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "not logged in — run: coon login") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestWhoamiExpiredSessionIsLocal(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	var hits int32
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			jsonHandler(`{"user":{},"scopes":[]}`)(w, r)
		},
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", &Session{
		Token:     "tok",
		ExpiresAt: time.Now().Add(-time.Minute).UnixMilli(),
		User:      api.User{Email: "a@b.com", Role: "user"},
	})

	_, stderr, code := run(t, "whoami")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "session expired — run: coon login") {
		t.Errorf("stderr = %q", stderr)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("expired session still made %d request(s)", got)
	}
}

func TestWhoamiUnauthorized(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": envelopeHandler(http.StatusUnauthorized, "UNAUTHORIZED", "session expired"),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	_, stderr, code := run(t, "whoami")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "session expired — run: coon login") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestWhoamiOutput(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	meBody := `{"user":{"id":"u1","email":"a@b.com","role":"user"},"scopes":[` +
		`{"projectId":"p1","projectName":"acme","canRead":true,"canWrite":true,"appIds":["api"]},` +
		`{"projectId":"p2","projectName":"other","canRead":true,"canWrite":false,"appIds":[]}]}`
	var gotAuth string
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			jsonHandler(meBody)(w, r)
		},
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok-123", "a@b.com", "user"))

	stdout, stderr, code := run(t, "whoami")
	if code != ExitOK {
		t.Fatalf("whoami exit = %d (stderr: %s)", code, stderr)
	}
	want := "email:   a@b.com\n" +
		"role:    user\n" +
		"scopes:  acme (r/w: api) | other (r: all)\n"
	if stdout != want {
		t.Errorf("whoami output =\n%q\nwant\n%q", stdout, want)
	}
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want the session bearer", gotAuth)
	}

	stdout, _, code = run(t, "whoami", "--json")
	if code != ExitOK {
		t.Fatalf("whoami --json exit = %d", code)
	}
	var me api.MeResponse
	if err := json.Unmarshal([]byte(stdout), &me); err != nil {
		t.Fatalf("--json output is not JSON: %v (%q)", err, stdout)
	}
	if me.User.Email != "a@b.com" || len(me.Scopes) != 2 {
		t.Errorf("--json me = %+v", me)
	}
}

func TestWhoamiAdminBypassLine(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": jsonHandler(`{"user":{"id":"u1","email":"boss@b.com","role":"admin"},"scopes":[]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "boss@b.com", "admin"))

	stdout, _, code := run(t, "whoami")
	if code != ExitOK {
		t.Fatalf("whoami exit = %d", code)
	}
	if !strings.Contains(stdout, "scopes:  (none — role bypass)") {
		t.Errorf("stdout = %q, want the role-bypass line", stdout)
	}
}

func TestLogoutDeletesSessionWhenServerUnreachable(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	stdout, stderr, code := run(t, "logout")
	if code != ExitOK {
		t.Fatalf("logout exit = %d, want 0 (stderr: %s)", code, stderr)
	}
	if want := "logged out of home\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing without --verbose", stderr)
	}
	if _, err := os.Stat(config.SessionPath("home")); !os.IsNotExist(err) {
		t.Errorf("session file survived logout (err = %v)", err)
	}
}

func TestLogoutVerboseReportsIgnoredServerError(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	_, stderr, code := run(t, "logout", "--verbose")
	if code != ExitOK {
		t.Errorf("logout exit = %d, want 0", code)
	}
	if !strings.Contains(stderr, "error:") {
		t.Errorf("verbose stderr = %q, want the ignored server error", stderr)
	}
	if _, err := os.Stat(config.SessionPath("home")); !os.IsNotExist(err) {
		t.Errorf("session file survived logout")
	}
}

func TestLogoutWithoutSession(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")

	stdout, _, code := run(t, "logout")
	if code != ExitOK || stdout != "logged out of home\n" {
		t.Errorf("logout = %q (exit %d)", stdout, code)
	}
}

// TestServerResolutionOrder checks the resolution ladder through observable
// behaviour: the project's server beats the registry default, and --server
// beats both.
func TestServerResolutionOrder(t *testing.T) {
	t.Run("project beats default", func(t *testing.T) {
		isolateConfig(t)
		projectDir := t.TempDir()
		srv := newTestServer(t, map[string]http.HandlerFunc{
			"GET /api/v1/me": jsonHandler(`{"user":{"id":"u1","email":"work@b.com","role":"user"},"scopes":[]}`),
		})
		registry, err := config.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if err := config.Add(registry, "home", "http://127.0.0.1:1"); err != nil {
			t.Fatalf("add home: %v", err)
		}
		if err := config.Add(registry, "work", srv.URL); err != nil {
			t.Fatalf("add work: %v", err)
		}
		if err := config.Use(registry, "home"); err != nil {
			t.Fatalf("use home: %v", err)
		}
		if err := config.Save(registry); err != nil {
			t.Fatalf("Save: %v", err)
		}
		writeProjectManifest(t, projectDir, "work")
		saveTestSession(t, "work", liveSession("tok", "work@b.com", "user"))
		t.Chdir(projectDir)

		stdout, stderr, code := run(t, "whoami")
		if code != ExitOK {
			t.Fatalf("whoami exit = %d (stderr: %s)", code, stderr)
		}
		if !strings.Contains(stdout, "work@b.com") {
			t.Errorf("stdout = %q, want the project server's identity", stdout)
		}
	})

	t.Run("flag beats project", func(t *testing.T) {
		isolateConfig(t)
		projectDir := t.TempDir()
		srv := newTestServer(t, map[string]http.HandlerFunc{
			"GET /api/v1/me": jsonHandler(`{"user":{"id":"u1","email":"home@b.com","role":"user"},"scopes":[]}`),
		})
		registry, err := config.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if err := config.Add(registry, "home", srv.URL); err != nil {
			t.Fatalf("add home: %v", err)
		}
		if err := config.Add(registry, "work", "http://127.0.0.1:1"); err != nil {
			t.Fatalf("add work: %v", err)
		}
		if err := config.Save(registry); err != nil {
			t.Fatalf("Save: %v", err)
		}
		writeProjectManifest(t, projectDir, "work")
		saveTestSession(t, "home", liveSession("tok", "home@b.com", "user"))
		t.Chdir(projectDir)

		stdout, stderr, code := run(t, "whoami", "--server", "home")
		if code != ExitOK {
			t.Fatalf("whoami exit = %d (stderr: %s)", code, stderr)
		}
		if !strings.Contains(stdout, "home@b.com") {
			t.Errorf("stdout = %q, want the flagged server's identity", stdout)
		}
	})

	t.Run("flag ignores a broken project file", func(t *testing.T) {
		isolateConfig(t)
		projectDir := t.TempDir()
		srv := newTestServer(t, map[string]http.HandlerFunc{
			"GET /api/v1/me": jsonHandler(`{"user":{"id":"u1","email":"home@b.com","role":"user"},"scopes":[]}`),
		})
		registerServer(t, "home", srv.URL)
		saveTestSession(t, "home", liveSession("tok", "home@b.com", "user"))
		if err := os.WriteFile(filepath.Join(projectDir, ".coon"), []byte("{not json"), 0o644); err != nil {
			t.Fatalf("write broken .coon: %v", err)
		}
		t.Chdir(projectDir)

		stdout, stderr, code := run(t, "whoami", "--server", "home")
		if code != ExitOK {
			t.Fatalf("whoami exit = %d, want 0 (stderr: %s)", code, stderr)
		}
		if !strings.Contains(stdout, "home@b.com") {
			t.Errorf("stdout = %q", stdout)
		}
	})
}
