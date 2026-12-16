package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coon/cli/internal/project"
)

const (
	// testProjectID and testAppID are fixed UUIDs for manifest fixtures.
	testProjectID  = "11111111-1111-4111-8111-111111111111"
	testAppID      = "22222222-2222-4222-8222-222222222222"
	testOtherAppID = "33333333-3333-4333-8333-333333333333"
	testEnvID      = "44444444-4444-4444-8444-444444444444"
)

// writeProjectManifest writes a valid .coon into dir with one app ("api") and
// two environments (dev/.dev.vars, prod/.env).
func writeProjectManifest(t *testing.T, dir, server string) *project.Config {
	t.Helper()
	cfg := &project.Config{
		Version: project.SchemaVersion,
		Server:  server,
		Project: project.Project{Name: "acme", ID: testProjectID},
		Apps:    []project.App{{Name: "api", ID: testAppID}},
		Environments: []project.Environment{
			{Name: "dev", FileType: project.FileTypeDevVars},
			{Name: "prod", FileType: project.FileTypeEnv},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, project.FileName), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return cfg
}

func TestInitNonInteractive(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	registerServer(t, "home", "https://coon.example.com")
	dir := t.TempDir()

	stdout, stderr, code := run(t, "init", "--project", "acme", "--dir", dir, "--project-id", testProjectID)
	if code != ExitOK {
		t.Fatalf("init exit = %d, want 0 (stderr: %s)", code, stderr)
	}

	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load written .coon: %v", err)
	}
	if cfg.Server != "home" || cfg.Project.Name != "acme" {
		t.Errorf("manifest = %+v, want server home / project acme", cfg)
	}
	if len(cfg.Environments) != 1 || cfg.Environments[0].Name != project.DefaultEnvironmentName {
		t.Errorf("environments = %+v, want the dev default", cfg.Environments)
	}
	gitignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	if !strings.Contains(string(gitignore), "# coon-generated env files") {
		t.Errorf(".gitignore missing the coon block: %q", gitignore)
	}

	for _, want := range []string{
		"initialized .coon for project acme",
		"coon app add <app>",
		"coon sync",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q missing %q", stdout, want)
		}
	}
}

func TestInitExplicitEnvsAndProjectID(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	registerServer(t, "home", "https://coon.example.com")
	dir := t.TempDir()

	stdout, stderr, code := run(t, "init",
		"--project", "acme",
		"--dir", dir,
		"--envs", "dev=.dev.vars,prod=.env",
		"--project-id", testProjectID,
	)
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr: %s)", code, stderr)
	}
	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load written .coon: %v", err)
	}
	if cfg.Project.ID != testProjectID {
		t.Errorf("project id = %q, want %q", cfg.Project.ID, testProjectID)
	}
	if len(cfg.Environments) != 2 || cfg.Environments[1] != (project.Environment{Name: "prod", FileType: project.FileTypeEnv}) {
		t.Errorf("environments = %+v", cfg.Environments)
	}
	if strings.Contains(stdout, "a local project id was generated") {
		t.Errorf("stdout claims a generated id with --project-id: %q", stdout)
	}
}

func TestInitNoGitignore(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	registerServer(t, "home", "https://coon.example.com")
	dir := t.TempDir()

	if _, stderr, code := run(t, "init", "--project", "acme", "--dir", dir, "--project-id", testProjectID, "--no-gitignore"); code != ExitOK {
		t.Fatalf("init exit = %d (stderr: %s)", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(err) {
		t.Errorf("--no-gitignore wrote .gitignore (err = %v)", err)
	}
}

func TestInitRequiresProjectNameWhenNonInteractive(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	registerServer(t, "home", "https://coon.example.com")

	_, stderr, code := run(t, "init", "--dir", t.TempDir())
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "project name is required") {
		t.Errorf("stderr = %q, want the project-name error", stderr)
	}
}

func TestInitInteractive(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	fakeTerminal(t, "acme\n\n")
	registerServer(t, "home", "https://coon.example.com")
	dir := t.TempDir()

	stdout, stderr, code := run(t, "init", "--dir", dir, "--project-id", testProjectID)
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "Project name: ") {
		t.Errorf("stdout %q has no project-name prompt", stdout)
	}
	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load written .coon: %v", err)
	}
	if cfg.Project.Name != "acme" {
		t.Errorf("project name = %q, want acme", cfg.Project.Name)
	}
	if len(cfg.Environments) != 1 || cfg.Environments[0].Name != project.DefaultEnvironmentName {
		t.Errorf("environments = %+v, want the prompted default", cfg.Environments)
	}
}

func TestInitRefusesInsideProject(t *testing.T) {
	isolateConfig(t)
	noTerminal(t)
	registerServer(t, "home", "https://coon.example.com")
	root := t.TempDir()
	writeProjectManifest(t, root, "home")
	t.Chdir(root)
	sub := filepath.Join(root, "sub")

	_, stderr, code := run(t, "init", "--project", "acme", "--dir", sub, "--project-id", testProjectID)
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "--force") {
		t.Errorf("stderr = %q, want the --force hint", stderr)
	}
	if _, err := os.Stat(filepath.Join(sub, project.FileName)); !os.IsNotExist(err) {
		t.Errorf("refused init still wrote .coon (err = %v)", err)
	}

	if _, stderr, code := run(t, "init", "--project", "acme", "--dir", sub, "--project-id", testProjectID, "--force"); code != ExitOK {
		t.Fatalf("init --force exit = %d (stderr: %s)", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(sub, project.FileName)); err != nil {
		t.Errorf("init --force did not write .coon: %v", err)
	}
}

func TestInitFlagErrors(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "bad project id",
			args:    []string{"init", "--project", "acme", "--project-id", "not-a-uuid"},
			wantErr: "--project-id",
		},
		{
			name:    "unknown server",
			args:    []string{"init", "--project", "acme", "--server", "ghost"},
			wantErr: "not found in the registry",
		},
		{
			name:    "bad env list",
			args:    []string{"init", "--project", "acme", "--envs", "dev"},
			wantErr: "want name=fileType",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			noProject(t)
			noTerminal(t)
			registerServer(t, "home", "https://coon.example.com")
			dir := t.TempDir()

			_, stderr, code := run(t, append(tt.args, "--dir", dir)...)
			if code != ExitFailure {
				t.Errorf("exit = %d, want %d (stderr: %s)", code, ExitFailure, stderr)
			}
			if !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantErr)
			}
		})
	}
}

func TestInitCreatesProjectAndEnvironmentsAsAdmin(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	dir := t.TempDir()

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"owner@test.dev","githubLogin":null,"role":"owner",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(`{"projects":[]}`),
		"POST /api/v1/admin/projects": jsonHandler(
			`{"id":"` + testProjectID + `","name":"acme","createdAt":0,"updatedAt":0}`),
		"POST /api/v1/admin/projects/" + testProjectID + "/environments": jsonHandler(
			`{"id":"` + testEnvID + `","projectId":"` + testProjectID + `","name":"dev",` +
				`"fileType":".dev.vars","createdAt":0,"updatedAt":0}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "owner@test.dev", "owner"))

	stdout, stderr, code := run(t, "init", "--project", "acme", "--dir", dir,
		"--envs", "dev=.dev.vars,prod=.env")
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{
		"created project acme (" + testProjectID + ")",
		"created environment dev (.dev.vars)",
		"created environment prod (.env)",
		"initialized .coon for project acme",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
	}

	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load .coon: %v", err)
	}
	if cfg.Project.ID != testProjectID || len(cfg.Environments) != 2 {
		t.Errorf("manifest = %+v", cfg)
	}
}

func TestInitAdoptsVisibleProjectAndEnvironments(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	dir := t.TempDir()

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"owner@test.dev","githubLogin":null,"role":"owner",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"` + testProjectID + `","name":"acme","apps":[],"environments":[` +
				`{"id":"` + testEnvID + `","name":"dev","fileType":".dev.vars"}]}]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "owner@test.dev", "owner"))

	stdout, stderr, code := run(t, "init", "--project", "acme", "--dir", dir,
		"--envs", "dev=.dev.vars")
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "using project acme ("+testProjectID+")") {
		t.Errorf("stdout = %q, want the adoption line", stdout)
	}
	if strings.Contains(stdout, "created project") {
		t.Errorf("stdout = %q, want no project creation", stdout)
	}

	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load .coon: %v", err)
	}
	if cfg.Project.ID != testProjectID {
		t.Errorf("project id = %q, want %q", cfg.Project.ID, testProjectID)
	}
}

func TestInitUserCannotCreateProject(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	dir := t.TempDir()

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"user@test.dev","githubLogin":null,"role":"user",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(`{"projects":[]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "user@test.dev", "user"))

	_, stderr, code := run(t, "init", "--project", "acme", "--dir", dir,
		"--envs", "dev=.dev.vars")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "ask an admin to create it") {
		t.Errorf("stderr = %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, project.FileName)); !os.IsNotExist(err) {
		t.Errorf("failed init wrote .coon (err = %v)", err)
	}
}

func TestInitRejectsServerFileTypeMismatch(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)
	dir := t.TempDir()

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"owner@test.dev","githubLogin":null,"role":"owner",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"` + testProjectID + `","name":"acme","apps":[],"environments":[` +
				`{"id":"` + testEnvID + `","name":"dev","fileType":".env"}]}]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "owner@test.dev", "owner"))

	_, stderr, code := run(t, "init", "--project", "acme", "--dir", dir,
		"--envs", "dev=.dev.vars")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, `exists on the server as ".env"`) {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAppInit(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeProjectManifest(t, dir, "home")
	t.Chdir(dir)

	stdout, stderr, code := run(t, "app", "init", "api")
	if code != ExitOK {
		t.Fatalf("app init exit = %d (stderr: %s)", code, stderr)
	}
	if want := "initialized .coon.api (dev, .dev.vars)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	app, err := project.LoadApp(filepath.Join(dir, ".coon.api"))
	if err != nil {
		t.Fatalf("load .coon.api: %v", err)
	}
	if app.App.Name != "api" || app.Environment != "dev" || app.FileType != project.FileTypeDevVars {
		t.Errorf("app manifest = %+v", app)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); err != nil {
		t.Errorf("app init did not manage .gitignore: %v", err)
	}
}

func TestAppInitFileTypeMismatch(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeProjectManifest(t, dir, "home")
	t.Chdir(dir)

	_, stderr, code := run(t, "app", "init", "api", "--env", "prod", "--file-type", project.FileTypeDevVars)
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	for _, want := range []string{`environment 'prod' in .coon is ".env"`, `".dev.vars"`} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".coon.api")); !os.IsNotExist(err) {
		t.Errorf("mismatched app init wrote the file (err = %v)", err)
	}
}

func TestAppInitOutsideProject(t *testing.T) {
	isolateConfig(t)
	noProject(t)

	_, stderr, code := run(t, "app", "init", "api")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "not in a coon project") {
		t.Errorf("stderr = %q, want the not-in-project message", stderr)
	}
}

func TestAppAddWithID(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)

	stdout, stderr, code := run(t, "app", "add", "api", "--id", testAppID)
	if code != ExitOK {
		t.Fatalf("app add exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{
		"added app api (" + testAppID + ") to .coon",
		"initialized .coon.api (dev, .dev.vars)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
	}

	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load .coon: %v", err)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0] != (project.App{Name: "api", ID: testAppID}) {
		t.Errorf("apps = %+v", cfg.Apps)
	}
	if _, err := project.LoadApp(filepath.Join(dir, ".coon.api")); err != nil {
		t.Errorf("app add did not scaffold .coon.api: %v", err)
	}

	// Declaring it again is a no-op, not an error: scripts can re-run safely.
	stdout, stderr, code = run(t, "app", "add", "api", "--id", testAppID)
	if code != ExitOK {
		t.Fatalf("second app add exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "already declared") {
		t.Errorf("stdout = %q, want the already-declared notice", stdout)
	}
	if !strings.Contains(stdout, "skipped .coon.api") {
		t.Errorf("stdout = %q, want the skipped scaffold notice", stdout)
	}
}

func TestAppAddResolvesIDFromServer(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"owner@test.dev","githubLogin":null,"role":"owner",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"` + testProjectID + `","name":"acme","apps":[` +
				`{"id":"` + testAppID + `","name":"api"},` +
				`{"id":"` + testOtherAppID + `","name":"web"}],"environments":[]}]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "owner@test.dev", "owner"))

	stdout, stderr, code := run(t, "app", "add", "api")
	if code != ExitOK {
		t.Fatalf("app add exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{
		"added app api (" + testAppID + ")",
		"initialized .coon.api (dev, .dev.vars)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
	}

	cfg, err := project.Load(filepath.Join(dir, project.FileName))
	if err != nil {
		t.Fatalf("load .coon: %v", err)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].ID != testAppID {
		t.Errorf("apps = %+v", cfg.Apps)
	}
}

func TestAppAddUnknownAppListsAvailable(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"user@test.dev","githubLogin":null,"role":"user",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"` + testProjectID + `","name":"acme","apps":[` +
				`{"id":"` + testOtherAppID + `","name":"web"}],"environments":[]}]}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "user@test.dev", "user"))

	_, stderr, code := run(t, "app", "add", "api")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	for _, want := range []string{`app "api" not found in project acme`, "available: web"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
}

func TestAppAddCreatesAppAsAdmin(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)

	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/config": jsonHandler(
			`{"serverName":"home","apiVersion":"v1","githubClientId":"cid"}`),
		"GET /api/v1/me": jsonHandler(
			`{"user":{"id":"u-1","email":"owner@test.dev","githubLogin":null,"role":"owner",` +
				`"createdAt":0,"updatedAt":0},"scopes":[]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"` + testProjectID + `","name":"acme","apps":[],"environments":[]}]}`),
		"POST /api/v1/admin/projects/" + testProjectID + "/apps": jsonHandler(
			`{"id":"` + testAppID + `","projectId":"` + testProjectID + `","name":"api",` +
				`"createdAt":0,"updatedAt":0}`),
	})
	registerServer(t, "home", srv.URL)
	saveTestSession(t, "home", liveSession("tok", "owner@test.dev", "owner"))

	stdout, stderr, code := run(t, "app", "add", "api")
	if code != ExitOK {
		t.Fatalf("app add exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{
		"created app api (" + testAppID + ")",
		"added app api (" + testAppID + ") to .coon",
		"initialized .coon.api (dev, .dev.vars)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
	}
}

func TestAppAddNeedsLoginWithoutID(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)
	registerServer(t, "home", "https://coon.example.com")

	_, stderr, code := run(t, "app", "add", "api")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "not logged in") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAppAddOutsideProject(t *testing.T) {
	isolateConfig(t)
	noProject(t)

	_, stderr, code := run(t, "app", "add", "api", "--id", testAppID)
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "not in a coon project") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAppAddRejectsInvalidName(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeManifestWithoutApps(t, dir, "home")
	t.Chdir(dir)

	_, stderr, code := run(t, "app", "add", "not an app", "--id", testAppID)
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "invalid app name") {
		t.Errorf("stderr = %q", stderr)
	}
}

// writeManifestWithoutApps writes a valid .coon whose apps array is empty, so
// `coon app add` has something to add.
func writeManifestWithoutApps(t *testing.T, dir, server string) *project.Config {
	t.Helper()
	cfg := &project.Config{
		Version:      project.SchemaVersion,
		Server:       server,
		Project:      project.Project{Name: "acme", ID: testProjectID},
		Apps:         []project.App{},
		Environments: []project.Environment{{Name: "dev", FileType: project.FileTypeDevVars}},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, project.FileName), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return cfg
}

func TestAppInitUndeclaredApp(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	writeProjectManifest(t, dir, "home")
	t.Chdir(dir)

	_, stderr, code := run(t, "app", "init", "web")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "not declared in .coon apps") {
		t.Errorf("stderr = %q", stderr)
	}
}
