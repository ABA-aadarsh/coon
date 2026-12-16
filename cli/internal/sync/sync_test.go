package sync

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

func TestSyncGeneratesFile(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(7, map[string]string{"B": "two words", "A": "1"}),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)
	path := filepath.Join(dir, project.FileTypeDevVars)

	var out, errOut bytes.Buffer
	results, code, err := Sync(SyncOptions{
		Project:  testConfig(),
		AppFiles: []string{appFile},
		Client:   api.NewClient(srv.URL),
		Out:      &out,
		Err:      &errOut,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if code != CodeOK {
		t.Errorf("code = %d, want %d (stderr: %s)", code, CodeOK, errOut.String())
	}
	if len(results) != 1 || results[0].Revision != 7 || results[0].Unchanged {
		t.Errorf("results = %+v", results)
	}
	if want := "api → .dev.vars (rev 7)\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}

	want := dotenv.Render(testAppID, "dev", 7, map[string]string{"A": "1", "B": "two words"}, nil)
	if got := readFile(t, path); got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat: %v", statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("mode = %o, want 600", perm)
		}
	}
}

func TestSyncAdoptsUnmanagedFileAsLocalSection(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(7, map[string]string{"A": "1"}),
	})
	dir := t.TempDir()
	path := filepath.Join(dir, project.FileTypeDevVars)
	writeFile(t, path, "DATABASE_URL=postgres://localhost/dev\nDEBUG=true\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	results, code, err := Sync(SyncOptions{
		Project:  testConfig(),
		AppFiles: []string{appFile},
		Client:   api.NewClient(srv.URL),
		Out:      &out,
		Err:      &errOut,
	})
	if err != nil || code != CodeOK {
		t.Fatalf("Sync: err=%v code=%d (stderr: %s)", err, code, errOut.String())
	}
	if results[0].Unchanged {
		t.Errorf("results = %+v, want a rewrite", results[0])
	}

	want := dotenv.Render(testAppID, "dev", 7, map[string]string{"A": "1"},
		[]string{"DATABASE_URL=postgres://localhost/dev", "DEBUG=true"})
	if got := readFile(t, path); got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
	if !strings.Contains(errOut.String(), "kept 2 existing line(s)") {
		t.Errorf("stderr = %q, want the adoption warning", errOut.String())
	}
}

func TestSyncPreservesLocalSectionAndShadows(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(9, map[string]string{"A": "server", "B": "2"}),
	})
	dir := t.TempDir()
	path := filepath.Join(dir, project.FileTypeDevVars)
	writeFile(t, path, "# coon:managed app="+testAppID+" env=dev rev=3\n"+
		dotenv.GeneratedLine+"\n"+
		"A=server-old\n"+
		"\n"+
		dotenv.LocalMarkerLine+"\n"+
		`# coon:shadowed A="stale" (server rev 2)`+"\n"+
		"A=http://localhost:3000\n"+
		"LOCAL_ONLY=yes\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	results, code, err := Sync(SyncOptions{
		Project:  testConfig(),
		AppFiles: []string{appFile},
		Client:   api.NewClient(srv.URL),
		Out:      &out,
		Err:      &errOut,
	})
	if err != nil || code != CodeOK {
		t.Fatalf("Sync: err=%v code=%d (stderr: %s)", err, code, errOut.String())
	}
	if results[0].Unchanged {
		t.Errorf("results = %+v, want a rewrite", results[0])
	}

	shadow := dotenv.BuildShadowComment("A", dotenv.SerializeValue("server"), 9)
	want := "# coon:managed app=" + testAppID + " env=dev rev=9\n" +
		dotenv.GeneratedLine + "\n" +
		"B=2\n" +
		"\n" +
		dotenv.LocalMarkerLine + "\n" +
		shadow + "\n" +
		"A=http://localhost:3000\n" +
		"LOCAL_ONLY=yes\n"
	if got := readFile(t, path); got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
	if want := "warning: api: 1 local key(s) shadow server keys: A\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestSyncUnchangedAndForceRegen(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(7, map[string]string{"A": "1"}),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)
	path := filepath.Join(dir, project.FileTypeDevVars)
	client := api.NewClient(srv.URL)

	runSync := func(force bool) (string, []Result, Code) {
		var out, errOut bytes.Buffer
		results, code, err := Sync(SyncOptions{
			Project: testConfig(), AppFiles: []string{appFile}, ForceRegen: force,
			Client: client, Out: &out, Err: &errOut,
		})
		if err != nil {
			t.Fatalf("Sync: %v", err)
		}
		return out.String(), results, code
	}

	runSync(false)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	before, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("stat: %v", statErr)
	}

	stdout, results, code := runSync(false)
	if code != CodeOK || !results[0].Unchanged {
		t.Fatalf("second sync = (%d, %+v), want unchanged", code, results[0])
	}
	if want := "api → .dev.vars (rev 7, unchanged)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	after, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("stat: %v", statErr)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("unchanged sync rewrote the file (%v -> %v)", before.ModTime(), after.ModTime())
	}

	stdout, results, code = runSync(true)
	if code != CodeOK || results[0].Unchanged {
		t.Fatalf("force sync = (%d, %+v), want a rewrite", code, results[0])
	}
	if want := "api → .dev.vars (rev 7)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	forced, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("stat: %v", statErr)
	}
	if forced.ModTime().Equal(before.ModTime()) {
		t.Errorf("--force-regen did not rewrite the file")
	}
}

func TestSyncReadScopeForbidden(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envelope(http.StatusForbidden, "FORBIDDEN", "no scope"),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	results, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if code != CodeForbidden {
		t.Errorf("code = %d, want %d", code, CodeForbidden)
	}
	if want := "error: api: no read scope (403)\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if got := out.String(); got != "" {
		t.Errorf("stdout = %q, want empty", got)
	}
	if _, statErr := os.Stat(filepath.Join(dir, project.FileTypeDevVars)); !os.IsNotExist(statErr) {
		t.Errorf("env file written despite the 403 (err=%v)", statErr)
	}
	if results[0].Code != CodeForbidden {
		t.Errorf("result = %+v", results[0])
	}
}

func TestSyncMissingAppNotFound(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: projectsHandler("acme", nil, nil),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if code != CodeFailure {
		t.Errorf("code = %d, want %d", code, CodeFailure)
	}
	if want := "error: api: NOT_FOUND app \"api\" is not visible in project \"acme\"\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestSyncMultiTargetHighestCode(t *testing.T) {
	webEnvPath := envAPIPath(testProjectID, testWebAppID, testEnvID)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: projectsHandler("acme",
			[]api.AppRef{{ID: testAppID, Name: "api"}, {ID: testWebAppID, Name: "web"}},
			[]api.EnvRef{{ID: testEnvID, Name: "dev", FileType: project.FileTypeDevVars}}),
		"GET " + testEnvPath: envGetHandler(4, map[string]string{"A": "1"}),
		"GET " + webEnvPath:  envelope(http.StatusForbidden, "FORBIDDEN", "no scope"),
	})
	dir := t.TempDir()
	apiFile := writeApp(t, dir, "api", testAppID)
	webFile := writeApp(t, dir, "web", testWebAppID)
	cfg := testConfig(
		project.App{Name: "api", ID: testAppID},
		project.App{Name: "web", ID: testWebAppID},
	)

	var out, errOut bytes.Buffer
	results, code, err := Sync(SyncOptions{
		Project: cfg, AppFiles: []string{apiFile, webFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if code != CodeForbidden {
		t.Errorf("code = %d, want %d", code, CodeForbidden)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v, want two targets", results)
	}
	if !strings.Contains(out.String(), "api → .dev.vars (rev 4)") {
		t.Errorf("stdout = %q", out.String())
	}
	if !strings.Contains(errOut.String(), "error: web: no read scope (403)") {
		t.Errorf("stderr = %q", errOut.String())
	}
	if got := readFile(t, filepath.Join(dir, project.FileTypeDevVars)); !strings.Contains(got, "A=1") {
		t.Errorf("api file = %q; the healthy target should still have synced", got)
	}
}

func TestSyncConflictFileWarning(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(3, map[string]string{"A": "1"}),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)
	writeFile(t, conflictPath(dir, "api"), "# coon conflict: app=x env=dev\n")

	var out, errOut bytes.Buffer
	if _, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	}); err != nil || code != CodeOK {
		t.Fatalf("Sync: err=%v code=%d", err, code)
	}
	want := "warning: api has an unresolved conflict file; edits staged there are not reflected in this sync\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestSyncDropsEmptyLocalMarker(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(7, map[string]string{"A": "1"}),
	})
	dir := t.TempDir()
	path := filepath.Join(dir, project.FileTypeDevVars)
	writeFile(t, path, "# coon:managed app="+testAppID+" env=dev rev=2\n"+
		dotenv.GeneratedLine+"\nA=old\n\n"+dotenv.LocalMarkerLine+"\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	if _, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	}); err != nil || code != CodeOK {
		t.Fatalf("Sync: err=%v code=%d (stderr: %s)", err, code, errOut.String())
	}
	want := dotenv.Render(testAppID, "dev", 7, map[string]string{"A": "1"}, nil)
	if got := readFile(t, path); got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
}

func TestSyncNoAppFiles(t *testing.T) {
	_, code, err := Sync(SyncOptions{Project: testConfig(), Client: api.NewClient("http://127.0.0.1:1")})
	if err == nil {
		t.Fatal("Sync with no app files = nil error")
	}
	if code != CodeFailure {
		t.Errorf("code = %d, want %d", code, CodeFailure)
	}
	if err.Error() != "no .coon.<app> files found" {
		t.Errorf("error = %q", err.Error())
	}
}

func TestSyncEnvFilterNoMatch(t *testing.T) {
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
	})
	var out, errOut bytes.Buffer
	_, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile}, EnvFilter: "prod",
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err == nil {
		t.Fatal("Sync with a non-matching filter = nil error")
	}
	if code != CodeFailure {
		t.Errorf("code = %d, want %d", code, CodeFailure)
	}
	if want := "no .coon.<app> files match --env prod"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestSyncUnauthorizedAborts(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: envelope(http.StatusUnauthorized, "UNAUTHORIZED", "expired"),
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err == nil {
		t.Fatal("Sync against a 401 = nil error")
	}
	if code != CodeAuth {
		t.Errorf("code = %d, want %d", code, CodeAuth)
	}
}
