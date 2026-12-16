package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

const (
	envTestProjectID = "11111111-1111-1111-1111-111111111111"
	envTestAppID     = "22222222-2222-2222-2222-222222222222"
	envTestEnvID     = "33333333-3333-3333-3333-333333333333"
)

// envTestAPIPath is the env endpoint the fixture targets.
func envTestAPIPath() string {
	return "/api/v1/projects/" + envTestProjectID +
		"/apps/" + envTestAppID + "/envs/" + envTestEnvID
}

// envTestProjects answers GET /api/v1/projects for the fixture project.
func envTestProjects() http.HandlerFunc {
	return jsonHandler(`{"projects":[{"id":"` + envTestProjectID + `","name":"acme",` +
		`"apps":[{"id":"` + envTestAppID + `","name":"api"}],` +
		`"environments":[{"id":"` + envTestEnvID + `","name":"dev","fileType":".dev.vars"}]}]}`)
}

// envTestConfig answers GET /api/v1/config with the api version this CLI
// speaks; every env command checks it before any data call (plans/07).
func envTestConfig() http.HandlerFunc {
	return jsonHandler(`{"serverName":"home","apiVersion":"v1","githubClientId":"test-client-id"}`)
}

// envTestEnv prepares a logged-in session against srvURL.
func envTestEnv(t *testing.T, srvURL string) {
	t.Helper()
	isolateConfig(t)
	registerServer(t, "home", srvURL)
	saveTestSession(t, "home", liveSession("test-token", "user@b.com", "user"))
}

// envTestProject writes a .coon and .coon.api in dir and chdirs there.
func envTestProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	writeFixtureProject(t, dir)
	return dir
}

// writeFixtureProject writes the project manifest and the api app file.
func writeFixtureProject(t *testing.T, dir string) {
	t.Helper()
	writeCLIFile(t, filepath.Join(dir, project.FileName), fmt.Sprintf(
		`{"version":1,"server":"home","project":{"name":"acme","id":%q},`+
			`"apps":[{"name":"api","id":%q}],`+
			`"environments":[{"name":"dev","fileType":".dev.vars"}]}`,
		envTestProjectID, envTestAppID))
	writeCLIFile(t, filepath.Join(dir, project.AppFileName("api")), fmt.Sprintf(
		`{"version":1,"app":{"name":"api","id":%q},"environment":"dev","fileType":".dev.vars"}`,
		envTestAppID))
}

// writeCLIFile writes content to path.
func writeCLIFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestEnvCommandsRegistered(t *testing.T) {
	root := NewRootCmd()
	for _, name := range []string{"sync", "push", "resolve"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Name() != name {
			t.Errorf("command %q not registered (err=%v)", name, err)
		}
	}
}

func TestSyncCommandGeneratesFile(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"GET " + envTestAPIPath(): jsonHandler(`{"revision":7,"values":{"TOKEN":"s3cr3t-value"},"updatedAt":0}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)

	stdout, stderr, code := run(t, "sync")
	if code != ExitOK {
		t.Fatalf("sync exit = %d (stderr: %s)", code, stderr)
	}
	if want := "api → .dev.vars (rev 7)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	for _, stream := range []string{stdout, stderr} {
		if strings.Contains(stream, "s3cr3t-value") {
			t.Errorf("output leaks an env value: %q", stream)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, project.FileTypeDevVars))
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}
	if !strings.HasPrefix(string(raw), dotenv.HeaderLine(envTestAppID, "dev", 7)) {
		t.Errorf("generated file = %q", string(raw))
	}
}

func TestSyncCommandForbidden(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"GET " + envTestAPIPath(): envelopeHandler(http.StatusForbidden, "FORBIDDEN", "no scope"),
	})
	envTestEnv(t, srv.URL)
	envTestProject(t)

	_, stderr, code := run(t, "sync")
	if code != ExitForbidden {
		t.Errorf("exit = %d, want %d", code, ExitForbidden)
	}
	if !strings.Contains(stderr, "error: api: no read scope (403)") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestSyncCommandSessionErrors(t *testing.T) {
	t.Run("not logged in", func(t *testing.T) {
		isolateConfig(t)
		noProject(t)
		registerServer(t, "home", "http://127.0.0.1:1")

		_, stderr, code := run(t, "sync")
		if code != ExitFailure {
			t.Errorf("exit = %d, want %d (not in a project first)", code, ExitFailure)
		}
		if !strings.Contains(stderr, "not in a coon project") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("missing session", func(t *testing.T) {
		isolateConfig(t)
		registerServer(t, "home", "http://127.0.0.1:1")
		envTestProject(t)

		_, stderr, code := run(t, "sync")
		if code != ExitAuth {
			t.Errorf("exit = %d, want %d", code, ExitAuth)
		}
		if !strings.Contains(stderr, "not logged in — run: coon login") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("expired session", func(t *testing.T) {
		isolateConfig(t)
		registerServer(t, "home", "http://127.0.0.1:1")
		saveTestSession(t, "home", &Session{Token: "tok", ExpiresAt: 1, User: api.User{Email: "a@b.com"}})
		envTestProject(t)

		_, stderr, code := run(t, "sync")
		if code != ExitAuth {
			t.Errorf("exit = %d, want %d", code, ExitAuth)
		}
		if !strings.Contains(stderr, "session expired — run: coon login") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("server rejects the token", func(t *testing.T) {
		srv := newTestServer(t, map[string]http.HandlerFunc{
			"GET /api/v1/config":   envTestConfig(),
			"GET /api/v1/projects": envelopeHandler(http.StatusUnauthorized, "UNAUTHORIZED", "expired"),
		})
		envTestEnv(t, srv.URL)
		envTestProject(t)

		_, stderr, code := run(t, "sync")
		if code != ExitAuth {
			t.Errorf("exit = %d, want %d", code, ExitAuth)
		}
		if !strings.Contains(stderr, "session expired — run: coon login") {
			t.Errorf("stderr = %q", stderr)
		}
	})
}

func TestSyncCommandOneOffPull(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"GET " + envTestAPIPath(): jsonHandler(`{"revision":5,"values":{"A":"1"},"updatedAt":0}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	out := filepath.Join(dir, ".env.prod")

	stdout, stderr, code := run(t, "sync", "--env", "dev", "--app", "api", "--out", out)
	if code != ExitOK {
		t.Fatalf("one-off pull exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "api → "+out+" (rev 5)") {
		t.Errorf("stdout = %q", stdout)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read pulled file: %v", err)
	}
	if want := dotenv.Render(envTestAppID, "dev", 5, map[string]string{"A": "1"}, nil); string(raw) != want {
		t.Errorf("pulled file = %q, want %q", string(raw), want)
	}
}

func TestSyncCommandFlagValidation(t *testing.T) {
	envTestProject(t)
	isolateConfig(t)
	registerServer(t, "home", "http://127.0.0.1:1")
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "app without out", args: []string{"sync", "--app", "api"}, want: "--app and --out must be used together"},
		{name: "out without app", args: []string{"sync", "--out", "x.env"}, want: "--app and --out must be used together"},
		{name: "app without env", args: []string{"sync", "--app", "api", "--out", "x.env"}, want: "--env is required with --app"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, code := run(t, tt.args...)
			if code != ExitFailure {
				t.Errorf("exit = %d, want %d", code, ExitFailure)
			}
			if !strings.Contains(stderr, tt.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.want)
			}
		})
	}
}

func TestPushCommandHappy(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"PUT " + envTestAPIPath(): jsonHandler(`{"revision":4}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 3, map[string]string{"A": "1"}, []string{"LOCAL=yes"}))

	stdout, stderr, code := run(t, "push")
	if code != ExitOK {
		t.Fatalf("push exit = %d (stderr: %s)", code, stderr)
	}
	if want := "api → dev (rev 4)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	raw, err := os.ReadFile(filepath.Join(dir, project.FileTypeDevVars))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if !strings.HasPrefix(string(raw), dotenv.HeaderLine(envTestAppID, "dev", 4)) {
		t.Errorf("header not rewritten: %q", string(raw))
	}
	if !strings.Contains(string(raw), "LOCAL=yes") {
		t.Errorf("local section lost: %q", string(raw))
	}
}

func TestPushCommandConflict(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"PUT " + envTestAPIPath(): envelopeHandler(http.StatusConflict, "CONFLICT", "revision mismatch"),
		"GET " + envTestAPIPath(): jsonHandler(`{"revision":42,"values":{"A":"remote"},"updatedAt":0}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 41, map[string]string{"A": "local"}, nil))

	stdout, stderr, code := run(t, "push")
	if code != ExitConflict {
		t.Fatalf("push exit = %d, want %d (stderr: %s)", code, ExitConflict, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "conflict: api diverged — resolve with: coon resolve api") {
		t.Errorf("stderr = %q", stderr)
	}
	conflictFile := filepath.Join(dir, project.AppFileName("api")+project.ConflictSuffix)
	if _, err := os.Stat(conflictFile); err != nil {
		t.Errorf("conflict file missing: %v", err)
	}
}

func TestResolveCommandTakeLocal(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"PUT " + envTestAPIPath(): jsonHandler(`{"revision":43}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 41, map[string]string{"A": "local"}, nil))
	conflictFile := filepath.Join(dir, project.AppFileName("api")+project.ConflictSuffix)
	writeCLIFile(t, conflictFile, dotenv.RenderConflict(envTestAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"}))

	stdout, stderr, code := run(t, "resolve", "api", "--take", "local")
	if code != ExitOK {
		t.Fatalf("resolve exit = %d (stderr: %s)", code, stderr)
	}
	if want := "api → .dev.vars (rev 43)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if _, err := os.Stat(conflictFile); !os.IsNotExist(err) {
		t.Errorf("conflict file still present (err=%v)", err)
	}
}

func TestResolveCommandUsageErrors(t *testing.T) {
	envTestProject(t)
	isolateConfig(t)
	registerServer(t, "home", "http://127.0.0.1:1")
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "no mode",
			args: []string{"resolve", "api"},
			want: "choose a resolve mode",
		},
		{
			name: "both modes",
			args: []string{"resolve", "api", "--take", "local", "--manual"},
			want: "--manual cannot be combined with --take",
		},
		{
			name: "bad side",
			args: []string{"resolve", "api", "--take", "theirs"},
			want: `--take must be "local" or "remote"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, code := run(t, tt.args...)
			if code != ExitFailure {
				t.Errorf("exit = %d, want %d", code, ExitFailure)
			}
			if !strings.Contains(stderr, tt.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.want)
			}
		})
	}
}

// TestEnvCommandsVerboseRedactsValues keeps the --verbose contract: request
// lines are printed, values never are.
func TestEnvCommandsVerboseRedactsValues(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":   envTestConfig(),
		"GET /api/v1/projects": envTestProjects(),
		"PUT " + envTestAPIPath(): func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"revision":4}`)
		},
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 3, map[string]string{"SECRET": "s3cr3t-value"}, nil))

	stdout, stderr, code := run(t, "push", "--verbose")
	if code != ExitOK {
		t.Fatalf("push exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stderr, "PUT "+envTestAPIPath()) {
		t.Errorf("verbose stderr has no request line: %q", stderr)
	}
	for _, stream := range []string{stdout, stderr} {
		if strings.Contains(stream, "s3cr3t-value") {
			t.Errorf("output leaks an env value: %q", stream)
		}
	}
}

// jsonTargetSummary mirrors the --json shape env_cmd.go emits, so the tests
// decode it structurally instead of matching JSON text.
type jsonTargetSummary struct {
	Targets []struct {
		App         string `json:"app"`
		File        string `json:"file"`
		Environment string `json:"environment"`
		Revision    *int   `json:"revision"`
		Status      string `json:"status"`
		Error       *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"targets"`
}

func decodeTargetSummary(t *testing.T, stdout string) jsonTargetSummary {
	t.Helper()
	var summary jsonTargetSummary
	// The whole stream must be one JSON document: an extra human line fails here.
	if err := json.Unmarshal([]byte(stdout), &summary); err != nil {
		t.Fatalf("stdout is not a single JSON summary: %v (%q)", err, stdout)
	}
	return summary
}

func TestSyncCommandJSON(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"GET " + envTestAPIPath(): jsonHandler(`{"revision":7,"values":{"TOKEN":"s3cr3t-value"},"updatedAt":0}`),
	})
	envTestEnv(t, srv.URL)
	envTestProject(t)

	stdout, stderr, code := run(t, "sync", "--json")
	if code != ExitOK {
		t.Fatalf("sync --json exit = %d (stderr: %s)", code, stderr)
	}
	summary := decodeTargetSummary(t, stdout)
	if len(summary.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(summary.Targets))
	}
	target := summary.Targets[0]
	if target.App != "api" || target.File != project.FileTypeDevVars ||
		target.Environment != "dev" || target.Status != "ok" {
		t.Errorf("target = %+v", target)
	}
	if target.Revision == nil || *target.Revision != 7 {
		t.Errorf("revision = %v, want 7", target.Revision)
	}
	if target.Error != nil {
		t.Errorf("error = %+v, want null", target.Error)
	}
	if strings.Contains(stdout, "api → .dev.vars") {
		t.Errorf("human line leaked into --json stdout: %q", stdout)
	}
	if strings.Contains(stdout, "s3cr3t-value") {
		t.Errorf("summary leaks an env value: %q", stdout)
	}

	// A second sync finds the file current: status "unchanged", same revision.
	stdout, stderr, code = run(t, "sync", "--json")
	if code != ExitOK {
		t.Fatalf("second sync --json exit = %d (stderr: %s)", code, stderr)
	}
	target = decodeTargetSummary(t, stdout).Targets[0]
	if target.Status != "unchanged" {
		t.Errorf("status = %q, want unchanged", target.Status)
	}
	if target.Revision == nil || *target.Revision != 7 {
		t.Errorf("revision = %v, want 7", target.Revision)
	}
}

func TestPushCommandJSON(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"PUT " + envTestAPIPath(): jsonHandler(`{"revision":4}`),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 3, map[string]string{"A": "1"}, nil))

	stdout, stderr, code := run(t, "push", "--json")
	if code != ExitOK {
		t.Fatalf("push --json exit = %d (stderr: %s)", code, stderr)
	}
	summary := decodeTargetSummary(t, stdout)
	if len(summary.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(summary.Targets))
	}
	target := summary.Targets[0]
	if target.App != "api" || target.File != project.FileTypeDevVars ||
		target.Environment != "dev" || target.Status != "ok" {
		t.Errorf("target = %+v", target)
	}
	if target.Revision == nil || *target.Revision != 4 {
		t.Errorf("revision = %v, want 4", target.Revision)
	}
	if target.Error != nil {
		t.Errorf("error = %+v, want null", target.Error)
	}
}

func TestPushCommandJSONError(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config":      envTestConfig(),
		"GET /api/v1/projects":    envTestProjects(),
		"PUT " + envTestAPIPath(): envelopeHandler(http.StatusForbidden, "FORBIDDEN", "write scope required"),
	})
	envTestEnv(t, srv.URL)
	dir := envTestProject(t)
	writeCLIFile(t, filepath.Join(dir, project.FileTypeDevVars),
		dotenv.Render(envTestAppID, "dev", 3, map[string]string{"A": "1"}, nil))

	stdout, stderr, code := run(t, "push", "--json")
	if code != ExitForbidden {
		t.Fatalf("push --json exit = %d, want %d (stderr: %s)", code, ExitForbidden, stderr)
	}
	summary := decodeTargetSummary(t, stdout)
	if len(summary.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(summary.Targets))
	}
	target := summary.Targets[0]
	if target.Status != "error" {
		t.Errorf("status = %q, want error", target.Status)
	}
	if target.Revision != nil {
		t.Errorf("revision = %v, want null", target.Revision)
	}
	if target.Error == nil || target.Error.Code != "FORBIDDEN" {
		t.Fatalf("error = %+v, want code FORBIDDEN", target.Error)
	}
	if !strings.Contains(target.Error.Message, "no write scope") {
		t.Errorf("error message = %q", target.Error.Message)
	}
	// The human diagnostic still reaches stderr, the summary stays parseable.
	if !strings.Contains(stderr, "error: api: no write scope (403)") {
		t.Errorf("stderr = %q", stderr)
	}
}
