//go:build integration

// Package e2e is the guarded CLI integration suite from
// plans/13-cli-testing.md. It runs only when COON_E2E_URL points at a booted
// local server; scripts/e2e.sh and scripts/e2e.ps1 boot that server, seed the
// session rows the fixed tokens need, create the project/apps/environments and
// scopes through the admin API, then run `go test -tags=integration`.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
)

// cliBinary is built once by TestMain and reused by every scenario.
var cliBinary string

// TestMain builds the CLI binary. When COON_E2E_URL is unset the suite is not
// running (plain `go test ./...`), so it exits without building anything and
// each scenario skips itself via requireEnv.
func TestMain(m *testing.M) {
	if os.Getenv("COON_E2E_URL") == "" {
		os.Exit(m.Run())
	}

	root, err := moduleRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: locate module root: %v\n", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "coon-e2e-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: create temp dir: %v\n", err)
		os.Exit(1)
	}
	bin := filepath.Join(dir, "coon")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}

	build := exec.Command("go", "build", "-o", bin, "./cmd/coon")
	build.Dir = root
	if out, buildErr := build.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "e2e: go build ./cmd/coon failed: %v\n%s\n", buildErr, out)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}

	cliBinary = bin
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// moduleRoot walks up from the working directory to the directory holding
// go.mod, so the binary builds from the module root regardless of the test
// runner's cwd.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found")
		}
		dir = parent
	}
}

// envVars is the harness configuration the shell scripts export.
type envVars struct {
	URL            string
	OwnerToken     string
	UserToken      string
	WriteOnlyToken string
	NoScopeToken   string
	ProjectName    string
}

// requireEnv reads the harness environment, skipping the scenario when the suite
// is not booted (`go test ./...` without the integration env).
func requireEnv(t *testing.T) envVars {
	t.Helper()
	base := os.Getenv("COON_E2E_URL")
	if base == "" {
		t.Skip("COON_E2E_URL not set; run scripts/e2e.sh (or scripts/e2e.ps1)")
	}
	project := os.Getenv("COON_E2E_PROJECT")
	if project == "" {
		project = "e2e-proj"
	}
	return envVars{
		URL:            strings.TrimRight(base, "/"),
		OwnerToken:     os.Getenv("COON_E2E_TOKEN"),
		UserToken:      os.Getenv("COON_E2E_USER_TOKEN"),
		WriteOnlyToken: os.Getenv("COON_E2E_WRITEONLY_TOKEN"),
		NoScopeToken:   os.Getenv("COON_E2E_NOSCOPE_TOKEN"),
		ProjectName:    project,
	}
}

// fixture is the seeded server state every scenario resolves its ids from.
type fixture struct {
	Project api.ProjectSummary
	App     api.AppRef
	Web     api.AppRef
	Dev     api.EnvRef
	Prod    api.EnvRef
}

// harness bundles the resolved environment, server fixture and the owner-token
// admin client (for establishing preconditions the CLI cannot set up itself).
type harness struct {
	t     *testing.T
	env   envVars
	fx    fixture
	owner *api.Client
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	env := requireEnv(t)
	owner := api.NewClient(env.URL)
	owner.Token = env.OwnerToken

	list, err := owner.ProjectsList(context.Background())
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	var project api.ProjectSummary
	for _, p := range list.Projects {
		if p.Name == env.ProjectName {
			project = p
			break
		}
	}
	if project.ID == "" {
		t.Fatalf("seeded project %q not visible to the owner token", env.ProjectName)
	}

	var fx fixture
	fx.Project = project
	for _, app := range project.Apps {
		switch app.Name {
		case "api":
			fx.App = app
		case "web":
			fx.Web = app
		}
	}
	for _, envRef := range project.Environments {
		switch envRef.Name {
		case "dev":
			fx.Dev = envRef
		case "prod":
			fx.Prod = envRef
		}
	}
	if fx.App.ID == "" || fx.Web.ID == "" || fx.Dev.ID == "" || fx.Prod.ID == "" {
		t.Fatalf("seeded fixture incomplete: %+v", project)
	}
	return &harness{t: t, env: env, fx: fx, owner: owner}
}

// configDir mirrors os.UserConfigDir() for the state directory the child
// process gets, so tests can write session files the CLI will read.
func configDir(stateDir string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(stateDir, "Library", "Application Support", "coon")
	default:
		return filepath.Join(stateDir, "coon")
	}
}

// cleanEnv strips the variables runCoon overrides, so a duplicate key can never
// win on Windows.
func cleanEnv() []string {
	blocked := map[string]bool{
		"XDG_CONFIG_HOME": true,
		"APPDATA":         true,
		"HOME":            true,
		"USERPROFILE":     true,
	}
	out := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if blocked[name] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// result is one CLI invocation's captured output and exit code.
type result struct {
	stdout string
	stderr string
	code   int
}

// runCoon execs the built binary in dir with an isolated config directory.
func runCoon(t *testing.T, dir, stateDir string, args ...string) result {
	t.Helper()
	cmd := exec.Command(cliBinary, args...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(),
		"XDG_CONFIG_HOME="+stateDir,
		"APPDATA="+stateDir,
		"HOME="+stateDir,
		"USERPROFILE="+stateDir,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run coon %v: %v", args, err)
		}
	}
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func wantExit(t *testing.T, res result, code int) {
	t.Helper()
	if res.code != code {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", res.code, code, res.stdout, res.stderr)
	}
}

func wantContains(t *testing.T, where, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("%s = %q, want it to contain %q", where, got, want)
	}
}

func wantNotContains(t *testing.T, where, got, unwanted string) {
	t.Helper()
	if strings.Contains(got, unwanted) {
		t.Fatalf("%s = %q, must not contain %q", where, got, unwanted)
	}
}

// writeSession writes the stored-session file the CLI reads after `coon login`.
func writeSession(t *testing.T, stateDir, token string, expiresAt int64) {
	t.Helper()
	dir := filepath.Join(configDir(stateDir), "servers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create session dir: %v", err)
	}
	body := fmt.Sprintf(
		`{"token":%q,"expiresAt":%d,"user":{"id":"u-e2e","email":"e2e@test.dev","role":"user"}}`,
		token, expiresAt,
	)
	if err := os.WriteFile(filepath.Join(dir, "e2e.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}
}

// state creates a fresh config directory with the e2e server registered and,
// when token is non-empty, a session that passes the local expiry check.
func (h *harness) state(token string) string {
	h.t.Helper()
	dir := h.t.TempDir()
	res := runCoon(h.t, dir, dir, "server", "add", "e2e", h.env.URL)
	wantExit(h.t, res, 0)
	if token != "" {
		writeSession(h.t, dir, token, time.Now().Add(time.Hour).UnixMilli())
	}
	return dir
}

// manifest renders a .coon with the fixture's apps and environments.
func (h *harness) manifest() map[string]any {
	return map[string]any{
		"version": 1,
		"server":  "e2e",
		"project": map[string]string{"name": h.env.ProjectName, "id": h.fx.Project.ID},
		"apps": []map[string]string{
			{"name": h.fx.App.Name, "id": h.fx.App.ID},
			{"name": h.fx.Web.Name, "id": h.fx.Web.ID},
		},
		"environments": []map[string]string{
			{"name": h.fx.Dev.Name, "fileType": h.fx.Dev.FileType},
			{"name": h.fx.Prod.Name, "fileType": h.fx.Prod.FileType},
		},
	}
}

// writeJSONFile marshals v with two-space indent and a trailing newline, the
// same committed form the CLI writes.
func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// writeManifest writes .coon into dir.
func (h *harness) writeManifest(dir string) {
	h.t.Helper()
	writeJSONFile(h.t, filepath.Join(dir, ".coon"), h.manifest())
}

// appFile renders one .coon.<app>.
func (h *harness) appFile(name, envName, fileType string) map[string]any {
	app := h.fx.App
	if name == h.fx.Web.Name {
		app = h.fx.Web
	}
	return map[string]any{
		"version":     1,
		"app":         map[string]string{"name": app.Name, "id": app.ID},
		"environment": envName,
		"fileType":    fileType,
	}
}

// writeAppFile writes .coon.<app> into dir.
func (h *harness) writeAppFile(dir, name string) {
	h.t.Helper()
	writeJSONFile(h.t, filepath.Join(dir, ".coon."+name), h.appFile(name, h.fx.Dev.Name, h.fx.Dev.FileType))
}

// projectDir creates a temp dir with a .coon and the given app files.
func (h *harness) projectDir(appNames ...string) string {
	h.t.Helper()
	dir := h.t.TempDir()
	h.writeManifest(dir)
	for _, name := range appNames {
		h.writeAppFile(dir, name)
	}
	return dir
}

// envDoc reads the api app's dev document as the owner.
func (h *harness) envDoc(app api.AppRef, envRef api.EnvRef) api.EnvResponse {
	h.t.Helper()
	doc, err := h.owner.EnvGet(context.Background(), h.fx.Project.ID, app.ID, envRef.ID)
	if err != nil {
		h.t.Fatalf("read env doc: %v", err)
	}
	return doc
}

// writeDoc replaces the document's values with the current revision as the CAS
// expectation and returns the new revision.
func (h *harness) writeDoc(app api.AppRef, envRef api.EnvRef, values map[string]string) int {
	h.t.Helper()
	current := h.envDoc(app, envRef)
	write, err := h.owner.EnvPut(context.Background(), h.fx.Project.ID, app.ID, envRef.ID, api.EnvWriteInput{
		ExpectedRevision: current.Revision,
		Values:           values,
	})
	if err != nil {
		h.t.Fatalf("write env doc: %v", err)
	}
	return write.Revision
}

// userID resolves a seeded slot's id through the admin API.
func (h *harness) userID(email string) string {
	h.t.Helper()
	slots, err := h.owner.AdminSlotsList(context.Background())
	if err != nil {
		h.t.Fatalf("list slots: %v", err)
	}
	for _, slot := range slots.Slots {
		if strings.EqualFold(slot.Email, email) {
			return slot.ID
		}
	}
	h.t.Fatalf("seeded slot %q not found", email)
	return ""
}

// setScope upserts a scope for a seeded user.
func (h *harness) setScope(userID string, canRead, canWrite bool, appIDs []string) {
	h.t.Helper()
	if _, err := h.owner.AdminScopeSet(context.Background(), api.ScopeSetInput{
		UserID:    userID,
		ProjectID: h.fx.Project.ID,
		CanRead:   canRead,
		CanWrite:  canWrite,
		AppIDs:    appIDs,
	}); err != nil {
		h.t.Fatalf("set scope: %v", err)
	}
}

// Scenario 1: init -> sync -> push roundtrip (plans/13-cli-testing.md).
func TestInitSyncPushRoundtrip(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.UserToken)
	dir := t.TempDir()

	res := runCoon(t, dir, state, "init",
		"--project", h.env.ProjectName,
		"--project-id", h.fx.Project.ID,
		"--envs", "dev=.dev.vars,prod=.env")
	wantExit(t, res, 0)
	if _, err := os.Stat(filepath.Join(dir, ".coon")); err != nil {
		t.Fatalf(".coon missing after init: %v", err)
	}

	// init is offline and declares no apps; the documented next step is to paste
	// the admin-created ids in, which also declares the app `app init` needs.
	h.writeManifest(dir)
	res = runCoon(t, dir, state, "app", "init", "api")
	wantExit(t, res, 0)

	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	wantContains(t, "sync stdout", res.stdout, "api → .dev.vars (rev ")

	path := filepath.Join(dir, h.fx.Dev.FileType)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}
	appID, envName, rev, ok := dotenv.ParseHeader(string(raw))
	if !ok || !strings.EqualFold(appID, h.fx.App.ID) || envName != "dev" {
		t.Fatalf("header = app %q env %q ok %v", appID, envName, ok)
	}
	if server := h.envDoc(h.fx.App, h.fx.Dev).Revision; server != rev {
		t.Fatalf("file rev %d, server rev %d", rev, server)
	}

	// Stage a local edit the way a user would, then push it.
	edited := string(raw) + "ROUNDTRIP=value-1\n"
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatalf("edit generated file: %v", err)
	}
	res = runCoon(t, dir, state, "push")
	wantExit(t, res, 0)
	wantContains(t, "push stdout", res.stdout, fmt.Sprintf("api → dev (rev %d)", rev+1))

	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pushed file: %v", err)
	}
	if _, _, newRev, ok := dotenv.ParseHeader(string(raw)); !ok || newRev != rev+1 {
		t.Fatalf("pushed header rev = %d (ok=%v), want %d", newRev, ok, rev+1)
	}
	doc := h.envDoc(h.fx.App, h.fx.Dev)
	if doc.Revision != rev+1 || doc.Values["ROUNDTRIP"] != "value-1" {
		t.Fatalf("server doc = rev %d values %v", doc.Revision, doc.Values)
	}
}

// Scenario 2: two sessions, stale push, conflict file, resolve --take local.
func TestConflictAndResolve(t *testing.T) {
	h := newHarness(t)
	stateA := h.state(h.env.UserToken)
	stateB := h.state(h.env.UserToken)
	dirA := h.projectDir("api")
	dirB := h.projectDir("api")

	res := runCoon(t, dirA, stateA, "sync")
	wantExit(t, res, 0)
	res = runCoon(t, dirB, stateB, "sync")
	wantExit(t, res, 0)

	pathA := filepath.Join(dirA, h.fx.Dev.FileType)
	rawA, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatalf("read A file: %v", err)
	}
	_, _, baseRev, ok := dotenv.ParseHeader(string(rawA))
	if !ok {
		t.Fatalf("A header unparseable: %q", string(rawA))
	}

	// B pushes a different value first, so A's revision goes stale.
	pathB := filepath.Join(dirB, h.fx.Dev.FileType)
	rawB, err := os.ReadFile(pathB)
	if err != nil {
		t.Fatalf("read B file: %v", err)
	}
	if err := os.WriteFile(pathB, []byte(string(rawB)+"CONFLICT=from-b\n"), 0o600); err != nil {
		t.Fatalf("edit B file: %v", err)
	}
	res = runCoon(t, dirB, stateB, "push")
	wantExit(t, res, 0)

	if err := os.WriteFile(pathA, []byte(string(rawA)+"CONFLICT=from-a\n"), 0o600); err != nil {
		t.Fatalf("edit A file: %v", err)
	}
	res = runCoon(t, dirA, stateA, "push")
	wantExit(t, res, 4)
	wantContains(t, "push stderr", res.stderr, "conflict: api diverged — resolve with: coon resolve api")

	conflictFile := filepath.Join(dirA, ".coon.api.conflict-resolve")
	conflictRaw, err := os.ReadFile(conflictFile)
	if err != nil {
		t.Fatalf("conflict file missing: %v", err)
	}
	conflict := string(conflictRaw)
	wantContains(t, "conflict file", conflict, "<<<<<<< local (rev ")
	wantContains(t, "conflict file", conflict, ">>>>>>> remote (rev ")
	wantContains(t, "conflict file", conflict, "CONFLICT=from-a")
	wantContains(t, "conflict file", conflict, "CONFLICT=from-b")

	res = runCoon(t, dirA, stateA, "resolve", "api", "--take", "local")
	wantExit(t, res, 0)
	wantContains(t, "resolve stdout", res.stdout, fmt.Sprintf("api → .dev.vars (rev %d)", baseRev+2))
	if _, err := os.Stat(conflictFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflict file still present (err=%v)", err)
	}

	doc := h.envDoc(h.fx.App, h.fx.Dev)
	if doc.Revision != baseRev+2 || doc.Values["CONFLICT"] != "from-a" {
		t.Fatalf("server doc = rev %d values %v", doc.Revision, doc.Values)
	}
}

// Scenario 3: write-only scope, push conflict, --force hint, no conflict file.
func TestWriteOnlyPushConflict(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.WriteOnlyToken)
	dir := t.TempDir()
	h.writeManifest(dir)
	h.writeAppFile(dir, "api")

	baseRev := h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{"GUARD": "1"})

	// Write-only cannot sync, so stage the file by hand at the current revision.
	path := filepath.Join(dir, h.fx.Dev.FileType)
	staged := dotenv.Render(h.fx.App.ID, h.fx.Dev.Name, baseRev, map[string]string{"GUARD": "2"}, nil)
	if err := os.WriteFile(path, []byte(staged), 0o600); err != nil {
		t.Fatalf("write staged file: %v", err)
	}
	// Diverge the server.
	h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{"GUARD": "3"})

	res := runCoon(t, dir, state, "push")
	wantExit(t, res, 4)
	wantContains(t, "push stderr", res.stderr, "use 'coon push --force' to overwrite")
	if _, err := os.Stat(filepath.Join(dir, ".coon.api.conflict-resolve")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("write-only conflict must not write a conflict file (err=%v)", err)
	}
}

// Scenario 4: no read scope -> sync exits 3 with a per-app error line.
func TestSyncNoReadScope(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.NoScopeToken)
	dir := h.projectDir("api")

	res := runCoon(t, dir, state, "sync")
	wantExit(t, res, 3)
	wantContains(t, "sync stderr", res.stderr, "error: api: no read scope (403)")
}

// Scenario 5: expired local session -> exit 2 with the login hint.
func TestSessionExpiry(t *testing.T) {
	h := newHarness(t)
	state := h.state("")
	writeSession(t, state, h.env.UserToken, time.Now().Add(-time.Hour).UnixMilli())
	dir := h.projectDir("api")

	res := runCoon(t, dir, state, "sync")
	wantExit(t, res, 2)
	wantContains(t, "sync stderr", res.stderr, "session expired — run: coon login")
}

// Scenario 6: a server speaking apiVersion v2 is rejected before any data call.
func TestServerCompat(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/config" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"serverName":"compat","apiVersion":"v2","githubClientId":"id"}`)
	}))
	defer srv.Close()

	state := h.state("")
	// Re-register under the test server's URL; `server remove` drops any session,
	// so the session file is written after the registry is final.
	runCoon(t, state, state, "server", "remove", "e2e")
	res := runCoon(t, state, state, "server", "add", "e2e", srv.URL)
	wantExit(t, res, 0)
	writeSession(t, state, h.env.UserToken, time.Now().Add(time.Hour).UnixMilli())

	dir := h.projectDir("api")
	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 5)
	wantContains(t, "sync stderr", res.stderr, "server api version v2 unsupported, upgrade coon")
}

// Scenario 7: one app out of scope, sync continues, highest code wins.
func TestMultiTargetPartialFailure(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.UserToken)
	userID := h.userID("e2e-user@test.dev")

	dir := h.projectDir("api")
	webDir := filepath.Join(dir, "web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatalf("create web dir: %v", err)
	}
	h.writeAppFile(webDir, "web")

	// Narrow the grant to the api app only, then restore the whole project.
	h.setScope(userID, true, true, []string{h.fx.App.ID})
	t.Cleanup(func() { h.setScope(userID, true, true, []string{}) })

	res := runCoon(t, dir, state, "sync")
	wantExit(t, res, 3)
	wantContains(t, "sync stdout", res.stdout, "api → .dev.vars (rev ")
	wantContains(t, "sync stderr", res.stderr, "error: web: no read scope (403)")
}

// Scenario 8: one-off pull to an explicit file, no .coon.<app> needed.
func TestOneOffPull(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.UserToken)
	dir := t.TempDir()
	h.writeManifest(dir)

	h.writeDoc(h.fx.App, h.fx.Prod, map[string]string{"PROD_KEY": "prod-value"})
	doc := h.envDoc(h.fx.App, h.fx.Prod)

	res := runCoon(t, dir, state, "sync", "--env", "prod", "--app", "api", "--out", ".env.prod")
	wantExit(t, res, 0)
	wantContains(t, "sync stdout", res.stdout, fmt.Sprintf("api → .env.prod (rev %d)", doc.Revision))

	out := filepath.Join(dir, ".env.prod")
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read pulled file: %v", err)
	}
	want := dotenv.Render(h.fx.App.ID, h.fx.Prod.Name, doc.Revision, doc.Values, nil)
	if string(raw) != want {
		t.Fatalf("pulled file = %q, want %q", string(raw), want)
	}
}

// Scenario 9: .gitignore managed once, idempotent, --no-gitignore skips.
func TestGitignoreManagement(t *testing.T) {
	h := newHarness(t)
	state := h.state("")

	dir := t.TempDir()
	initArgs := []string{"init",
		"--project", h.env.ProjectName,
		"--project-id", h.fx.Project.ID,
		"--envs", "dev=.dev.vars,prod=.env"}
	res := runCoon(t, dir, state, initArgs...)
	wantExit(t, res, 0)

	gitignore := filepath.Join(dir, ".gitignore")
	raw, err := os.ReadFile(gitignore)
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	first := string(raw)
	wantContains(t, ".gitignore", first, "# coon-generated env files")
	wantContains(t, ".gitignore", first, ".coon.*.conflict-resolve")
	if got := strings.Count(first, ".dev.vars"); got != 1 {
		t.Fatalf(".dev.vars appears %d times, want 1: %q", got, first)
	}

	// Re-running init must not append the block twice.
	res = runCoon(t, dir, state, append(initArgs, "--force")...)
	wantExit(t, res, 0)
	raw, err = os.ReadFile(gitignore)
	if err != nil {
		t.Fatalf("read .gitignore after re-init: %v", err)
	}
	if string(raw) != first {
		t.Fatalf(".gitignore changed on re-init:\nfirst: %q\nnow:   %q", first, string(raw))
	}

	// app init appends nothing when the block is already present.
	h.writeManifest(dir)
	res = runCoon(t, dir, state, "app", "init", "api")
	wantExit(t, res, 0)
	raw, err = os.ReadFile(gitignore)
	if err != nil {
		t.Fatalf("read .gitignore after app init: %v", err)
	}
	if string(raw) != first {
		t.Fatalf(".gitignore changed on app init:\nfirst: %q\nnow:   %q", first, string(raw))
	}

	// --no-gitignore writes no file at all.
	skipDir := t.TempDir()
	res = runCoon(t, skipDir, state, append(initArgs, "--no-gitignore")...)
	wantExit(t, res, 0)
	if _, err := os.Stat(filepath.Join(skipDir, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--no-gitignore still wrote .gitignore (err=%v)", err)
	}
}

// Scenario 10: sync and push never print a value.
func TestValuesNeverPrinted(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.UserToken)
	dir := h.projectDir("api")

	const seeded = "s3cr3t-e2e-value-9001"
	const edited = "s3cr3t-e2e-edited-9002"
	h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{"SECRET_TOKEN": seeded})

	res := runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	wantNotContains(t, "sync stdout", res.stdout, seeded)
	wantNotContains(t, "sync stderr", res.stderr, seeded)

	path := filepath.Join(dir, h.fx.Dev.FileType)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}
	// The value is on disk (that is the point of sync); the terminal stays clean.
	wantContains(t, "generated file", string(raw), seeded)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), seeded, edited)), 0o600); err != nil {
		t.Fatalf("edit generated file: %v", err)
	}

	res = runCoon(t, dir, state, "push")
	wantExit(t, res, 0)
	for _, stream := range []string{res.stdout, res.stderr} {
		wantNotContains(t, "push output", stream, edited)
		wantNotContains(t, "push output", stream, seeded)
	}

	// The JSON summary must be just as silent.
	res = runCoon(t, dir, state, "sync", "--json")
	wantExit(t, res, 0)
	wantNotContains(t, "sync --json stdout", res.stdout, seeded)
}

// Scenario 11: local section — preserved by sync, ignored by push, shadowed
// keys annotated and refreshed, deleted server keys leave the local key alone,
// resolve keeps the section and an empty section drops the marker.
func TestLocalSection(t *testing.T) {
	h := newHarness(t)
	state := h.state(h.env.UserToken)
	dir := h.projectDir("api")
	path := filepath.Join(dir, h.fx.Dev.FileType)

	const shadowKey = "S11_API_URL"
	const keepKey = "S11_KEEP"
	const serverURL = "https://one.example.com"
	const localURL = "http://localhost:3000"

	// (c) shadowed key: server and local both define S11_API_URL.
	rev := h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{shadowKey: serverURL, keepKey: "1"})
	res := runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}
	local := "\n" + dotenv.LocalMarkerLine + "\nLOCAL_ONLY=keep-me\n" + shadowKey + "=" + localURL + "\n"
	if err := os.WriteFile(path, []byte(string(raw)+local), 0o600); err != nil {
		t.Fatalf("add local section: %v", err)
	}

	// (a) sync preserves local keys and re-appends the marker + shadow comment.
	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	wantContains(t, "sync stderr", res.stderr, "1 local key(s) shadow server keys: "+shadowKey)

	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read synced file: %v", err)
	}
	content := string(raw)
	wantContains(t, "synced file", content, dotenv.LocalMarkerLine)
	wantContains(t, "synced file", content, "LOCAL_ONLY=keep-me")
	wantContains(t, "synced file", content, shadowKey+"="+localURL)
	shadow := dotenv.BuildShadowComment(shadowKey, dotenv.SerializeValue(serverURL), rev)
	wantContains(t, "synced file", content, shadow)

	managed, _, markerPresent := dotenv.SplitLocal(content)
	if !markerPresent {
		t.Fatalf("marker missing after sync: %q", content)
	}
	wantNotContains(t, "managed section", managed, shadowKey+"=")
	wantContains(t, "managed section", managed, keepKey+"=1")

	// (b) push ignores the local section: the server never receives it, and the
	// shadowed server key is omitted from the managed section.
	res = runCoon(t, dir, state, "push")
	wantExit(t, res, 0)
	doc := h.envDoc(h.fx.App, h.fx.Dev)
	if _, ok := doc.Values["LOCAL_ONLY"]; ok {
		t.Fatalf("push uploaded a local-only key: %v", doc.Values)
	}
	if _, ok := doc.Values[shadowKey]; ok {
		t.Fatalf("push uploaded the shadowed key: %v", doc.Values)
	}
	if doc.Values[keepKey] != "1" {
		t.Fatalf("server values = %v", doc.Values)
	}

	// (d) a server value change refreshes the shadow comment on the next sync.
	rev = h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{shadowKey: "https://two.example.com", keepKey: "1"})
	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read synced file: %v", err)
	}
	content = string(raw)
	updated := dotenv.BuildShadowComment(shadowKey, dotenv.SerializeValue("https://two.example.com"), rev)
	wantContains(t, "synced file", content, updated)
	wantNotContains(t, "synced file", content, "one.example.com")
	wantContains(t, "synced file", content, shadowKey+"="+localURL)

	// (e) a deleted server key drops the shadow comment; the local key stays.
	h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{keepKey: "1"})
	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read synced file: %v", err)
	}
	content = string(raw)
	wantNotContains(t, "synced file", content, "# coon:shadowed "+shadowKey)
	wantContains(t, "synced file", content, shadowKey+"="+localURL)
	wantContains(t, "synced file", content, "LOCAL_ONLY=keep-me")

	// (f) resolve --take remote keeps the local section untouched.
	staged := strings.Replace(content, keepKey+"=1", keepKey+"=2-staged", 1)
	if staged == content {
		t.Fatalf("staging edit did not apply: %q", content)
	}
	if err := os.WriteFile(path, []byte(staged), 0o600); err != nil {
		t.Fatalf("stage edit: %v", err)
	}
	h.writeDoc(h.fx.App, h.fx.Dev, map[string]string{keepKey: "9"})

	res = runCoon(t, dir, state, "push")
	wantExit(t, res, 4)

	res = runCoon(t, dir, state, "resolve", "api", "--take", "remote")
	wantExit(t, res, 0)
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read resolved file: %v", err)
	}
	content = string(raw)
	wantContains(t, "resolved file", content, keepKey+"=9")
	wantContains(t, "resolved file", content, dotenv.LocalMarkerLine)
	wantContains(t, "resolved file", content, "LOCAL_ONLY=keep-me")
	wantContains(t, "resolved file", content, shadowKey+"="+localURL)

	// (g) an empty local section drops the marker entirely.
	cur := h.envDoc(h.fx.App, h.fx.Dev).Revision
	empty := dotenv.Render(h.fx.App.ID, h.fx.Dev.Name, cur, map[string]string{keepKey: "9"}, nil) +
		"\n" + dotenv.LocalMarkerLine + "\n"
	if err := os.WriteFile(path, []byte(empty), 0o600); err != nil {
		t.Fatalf("write empty local section: %v", err)
	}
	res = runCoon(t, dir, state, "sync")
	wantExit(t, res, 0)
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	wantNotContains(t, "final file", string(raw), dotenv.LocalMarkerLine)
}
