package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
	"github.com/coon/cli/internal/project"
)

// run executes the root command in-process and mirrors main's behaviour: on
// error it writes "error: <msg>" to stderr and reports the mapped exit code.
// No network, no config dir access — hermetic by construction.
func run(t *testing.T, args ...string) (stdout, stderr string, code ExitCode) {
	t.Helper()

	var outBuf, errBuf bytes.Buffer
	cmd := NewRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)

	err := cmd.Execute()
	code = ExitCodeFor(err)
	if err != nil {
		fmt.Fprintf(&errBuf, "error: %v\n", err)
	}
	return outBuf.String(), errBuf.String(), code
}

// isolateConfig points os.UserConfigDir at a fresh temp directory, so tests
// never read or write the real registry or session files.
func isolateConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return dir
}

// noProject makes the working directory a fresh directory with no .coon above
// it, so server resolution cannot pick a project's server.
func noProject(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
}

// registerServer adds a registry entry and makes it the default.
func registerServer(t *testing.T, name, serverURL string) {
	t.Helper()
	registry, err := config.Load()
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	if err := config.Add(registry, name, serverURL); err != nil {
		t.Fatalf("add server %s: %v", name, err)
	}
	if err := config.Use(registry, name); err != nil {
		t.Fatalf("use server %s: %v", name, err)
	}
	if err := config.Save(registry); err != nil {
		t.Fatalf("save registry: %v", err)
	}
}

// saveTestSession stores a session as `coon login` would.
func saveTestSession(t *testing.T, name string, sess *Session) {
	t.Helper()
	if err := SaveSession(name, sess); err != nil {
		t.Fatalf("save session for %s: %v", name, err)
	}
}

// liveSession is a session that passes the local expiry check.
func liveSession(token, email, role string) *Session {
	return &Session{
		Token:     token,
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
		User:      api.User{ID: "u-1", Email: email, Role: role},
	}
}

// noTerminal forces the non-interactive path for commands under test.
func noTerminal(t *testing.T) {
	t.Helper()
	prevTTY, prevIn := stdinIsTerminal, stdinReader
	stdinIsTerminal = func() bool { return false }
	stdinReader = strings.NewReader("")
	t.Cleanup(func() { stdinIsTerminal, stdinReader = prevTTY, prevIn })
}

// fakeTerminal makes init believe it runs on a terminal with the given input.
func fakeTerminal(t *testing.T, input string) {
	t.Helper()
	prevTTY, prevIn := stdinIsTerminal, stdinReader
	stdinIsTerminal = func() bool { return true }
	stdinReader = strings.NewReader(input)
	t.Cleanup(func() { stdinIsTerminal, stdinReader = prevTTY, prevIn })
}

// stubBrowser replaces the browser opener for one test.
func stubBrowser(t *testing.T, open func(string) error) {
	t.Helper()
	prev := openBrowserFunc
	openBrowserFunc = open
	t.Cleanup(func() { openBrowserFunc = prev })
}

// newTestServer starts an httptest server whose routes are keyed by ServeMux
// pattern ("GET /api/v1/me"). It is closed when the test ends.
func newTestServer(t *testing.T, routes map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for pattern, handler := range routes {
		mux.HandleFunc(pattern, handler)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// jsonHandler answers 200 with a fixed JSON body.
func jsonHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// envelopeHandler answers status with a server error envelope.
func envelopeHandler(status int, code, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, code, message)
	}
}

// decodeBody decodes a JSON request body into out.
func decodeBody(t *testing.T, r *http.Request, out any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		t.Errorf("decode request body: %v", err)
	}
}

func TestRootCommand(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		wantCode       ExitCode
		stdoutPattern  string
		stdoutContains string
		stderrContains string
	}{
		{
			name:          "version flag",
			args:          []string{"--version"},
			wantCode:      ExitOK,
			stdoutPattern: `\Acoon \S+\n\z`,
		},
		{
			name:           "help flag",
			args:           []string{"--help"},
			wantCode:       ExitOK,
			stdoutContains: "Usage:",
		},
		{
			name:           "unknown command",
			args:           []string{"definitely-not-a-command"},
			wantCode:       ExitFailure,
			stderrContains: "error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr, code := run(t, tt.args...)

			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (stderr: %s)", code, tt.wantCode, stderr)
			}
			if tt.stdoutPattern != "" {
				if !regexp.MustCompile(tt.stdoutPattern).MatchString(stdout) {
					t.Errorf("stdout = %q, want match %q", stdout, tt.stdoutPattern)
				}
			}
			if tt.stdoutContains != "" && !strings.Contains(stdout, tt.stdoutContains) {
				t.Errorf("stdout = %q, want it to contain %q", stdout, tt.stdoutContains)
			}
			if tt.stderrContains != "" && !strings.Contains(stderr, tt.stderrContains) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.stderrContains)
			}
		})
	}
}

func TestRootCommandPersistentFlags(t *testing.T) {
	cmd := NewRootCmd()
	for _, name := range []string{"server", "verbose"} {
		if cmd.PersistentFlags().Lookup(name) == nil {
			t.Errorf("persistent flag --%s not registered", name)
		}
	}
}

// TestCommandTree pins the v1 command tree from plans/07-cli-overview.md.
func TestCommandTree(t *testing.T) {
	root := NewRootCmd()
	want := map[string][]string{
		"server": {"add", "list", "use", "remove"},
		"app":    {"init"},
		"admin":  {"slot", "admins", "project", "app", "env", "scope", "audit"},
	}
	for name, subs := range want {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Name() != name {
			t.Fatalf("command %q not registered (err=%v)", name, err)
		}
		for _, sub := range subs {
			child, _, err := cmd.Find([]string{sub})
			if err != nil || child.Name() != sub {
				t.Errorf("%s %s not registered (err=%v)", name, sub, err)
			}
		}
	}
	for _, name := range []string{"login", "logout", "whoami", "init"} {
		if cmd, _, err := root.Find([]string{name}); err != nil || cmd.Name() != name {
			t.Errorf("command %q not registered (err=%v)", name, err)
		}
	}
	// The nested admin groups carry their own leaves.
	leaf := map[string][]string{
		"admin slot":    {"add", "list", "remove", "reset"},
		"admin admins":  {"list", "add", "remove"},
		"admin project": {"create", "list", "delete"},
		"admin app":     {"create", "delete"},
		"admin env":     {"create", "delete"},
		"admin scope":   {"set", "list", "remove"},
	}
	for path, subs := range leaf {
		parent, _, err := root.Find(strings.Split(path, " "))
		if err != nil {
			t.Fatalf("%s not found: %v", path, err)
		}
		for _, sub := range subs {
			child, _, err := parent.Find([]string{sub})
			if err != nil || child.Name() != sub {
				t.Errorf("%s %s not registered (err=%v)", path, sub, err)
			}
		}
	}
}

func TestExitCodeFor(t *testing.T) {
	errAuth := errors.New("session expired")
	t.Run("exit wrappers", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
			want ExitCode
		}{
			{name: "success", err: nil, want: ExitOK},
			{name: "plain error is failure", err: errors.New("bad config"), want: ExitFailure},
			{name: "wrapped auth error", err: WithExitCode(ExitAuth, errAuth), want: ExitAuth},
			{name: "wrapped forbidden error", err: WithExitCode(ExitForbidden, errAuth), want: ExitForbidden},
			{name: "wrapped conflict error", err: WithExitCode(ExitConflict, errAuth), want: ExitConflict},
			{name: "wrapped network error", err: WithExitCode(ExitNetwork, errAuth), want: ExitNetwork},
			{
				name: "nested wrap keeps code",
				err:  fmt.Errorf("sync app api: %w", WithExitCode(ExitNetwork, errAuth)),
				want: ExitNetwork,
			},
			{name: "explicit code beats the inner type", err: WithExitCode(ExitAuth, &api.Error{Code: "CONFLICT"}), want: ExitAuth},
			{name: "nil err ignores code", err: WithExitCode(ExitAuth, nil), want: ExitOK},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := ExitCodeFor(tt.err); got != tt.want {
					t.Errorf("ExitCodeFor(%v) = %d, want %d", tt.err, got, tt.want)
				}
			})
		}
	})

	t.Run("api error codes", func(t *testing.T) {
		tests := []struct {
			code string
			want ExitCode
		}{
			{"UNAUTHORIZED", ExitAuth},
			{"FORBIDDEN", ExitForbidden},
			{"SLOT_NOT_FOUND", ExitForbidden},
			{"ACCOUNT_MISMATCH", ExitForbidden},
			{"CONFLICT", ExitConflict},
			{"NOT_FOUND", ExitFailure},
			{"VALIDATION", ExitFailure},
			{"BAD_STATE", ExitFailure},
			{"OAUTH_FAILED", ExitFailure},
			{"RATE_LIMITED", ExitFailure},
			{"SERVER_ERROR", ExitNetwork},
		}
		for _, tt := range tests {
			t.Run(tt.code, func(t *testing.T) {
				err := fmt.Errorf("GET /api/v1/x: %w", &api.Error{Code: tt.code, Message: "boom"})
				if got := ExitCodeFor(err); got != tt.want {
					t.Errorf("ExitCodeFor(%s) = %d, want %d", tt.code, got, tt.want)
				}
			})
		}
	})

	t.Run("api error without a code", func(t *testing.T) {
		tests := []struct {
			status int
			want   ExitCode
		}{
			{http.StatusUnauthorized, ExitAuth},
			{http.StatusForbidden, ExitForbidden},
			{http.StatusConflict, ExitConflict},
			{http.StatusInternalServerError, ExitNetwork},
			{http.StatusBadGateway, ExitNetwork},
			{http.StatusBadRequest, ExitFailure},
		}
		for _, tt := range tests {
			t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
				err := &api.Error{HTTPStatus: tt.status}
				if got := ExitCodeFor(err); got != tt.want {
					t.Errorf("ExitCodeFor(HTTP %d) = %d, want %d", tt.status, got, tt.want)
				}
			})
		}
	})

	t.Run("unauthorized wrapper", func(t *testing.T) {
		err := fmt.Errorf("GET /me: %w", &api.UnauthorizedError{Err: &api.Error{Code: "UNAUTHORIZED", HTTPStatus: 401}})
		if got := ExitCodeFor(err); got != ExitAuth {
			t.Errorf("ExitCodeFor(%v) = %d, want %d", err, got, ExitAuth)
		}
		err = &api.UnauthorizedError{}
		if got := ExitCodeFor(err); got != ExitAuth {
			t.Errorf("ExitCodeFor(empty UnauthorizedError) = %d, want %d", got, ExitAuth)
		}
	})

	t.Run("version mismatch", func(t *testing.T) {
		err := fmt.Errorf("GET /api/v1/config: %w", &api.VersionMismatchError{Found: "v2"})
		if got := ExitCodeFor(err); got != ExitNetwork {
			t.Errorf("ExitCodeFor(%v) = %d, want %d", err, got, ExitNetwork)
		}
	})

	t.Run("network errors", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
		}{
			{name: "url error", err: &url.Error{Op: "Get", URL: "http://127.0.0.1:1", Err: errors.New("dial tcp: connection refused")}},
			{name: "wrapped url error", err: fmt.Errorf("GET /api/v1/me: %w", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("timeout")})},
			{name: "deadline", err: fmt.Errorf("GET /x: %w", context.DeadlineExceeded)},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := ExitCodeFor(tt.err); got != ExitNetwork {
					t.Errorf("ExitCodeFor(%v) = %d, want %d", tt.err, got, ExitNetwork)
				}
			})
		}
	})

	t.Run("config and project errors", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
		}{
			{name: "config invalid sentinel", err: config.ErrConfigInvalid},
			{name: "config invalid typed", err: &config.InvalidError{Path: "config.json", Err: errors.New("bad json")}},
			{name: "server not found", err: &config.ServerNotFoundError{Name: "home"}},
			{name: "no server", err: config.ErrNoServer},
			{name: "not in project", err: project.ErrNotInProject},
			{name: "already in project", err: project.ErrAlreadyInProject},
			{name: "invalid project file", err: &project.ValidationError{Path: ".coon", Line: 3, Msg: "bad"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := ExitCodeFor(tt.err); got != ExitFailure {
					t.Errorf("ExitCodeFor(%v) = %d, want %d", tt.err, got, ExitFailure)
				}
			})
		}
	})
}
