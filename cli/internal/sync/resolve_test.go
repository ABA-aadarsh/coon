package sync

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// resolveRoutes serves the project summary plus one PUT handler.
func resolveRoutes(put http.HandlerFunc) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath:  put,
	}
}

// generatedWithLocal is the on-disk env file resolve rewrites: managed values
// plus a local section that must survive untouched.
func generatedWithLocal(t *testing.T, rev int) string {
	t.Helper()
	return "# coon:managed app=" + testAppID + " env=dev rev=" + itoa(rev) + "\n" +
		dotenv.GeneratedLine + "\n" +
		"A=local\n" +
		"\n" +
		dotenv.LocalMarkerLine + "\n" +
		"LOCAL_ONLY=1\n"
}

func TestResolveTakeLocal(t *testing.T) {
	var body api.EnvWriteInput
	srv := newTestServer(t, resolveRoutes(func(w http.ResponseWriter, r *http.Request) {
		decodeWrite(t, r, &body)
		writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 43})
	}))
	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)
	generatedPath := filepath.Join(dir, project.FileTypeDevVars)
	writeFile(t, generatedPath, generatedWithLocal(t, 41))
	writeFile(t, conflictPath(dir, "api"), dotenv.RenderConflict(testAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"}))

	var out, errOut bytes.Buffer
	res, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Take: "local",
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Revision != 43 {
		t.Errorf("result = %+v", res)
	}
	if body.ExpectedRevision != 42 {
		t.Errorf("expectedRevision = %d, want the conflict file's remote rev 42", body.ExpectedRevision)
	}
	if body.Values["A"] != "local" {
		t.Errorf("values = %#v, want the local side", body.Values)
	}
	want := dotenv.Render(testAppID, "dev", 43, map[string]string{"A": "local"}, []string{"LOCAL_ONLY=1"})
	if got := readFile(t, generatedPath); got != want {
		t.Errorf("generated file = %q, want %q", got, want)
	}
	if _, statErr := os.Stat(conflictPath(dir, "api")); !os.IsNotExist(statErr) {
		t.Errorf("conflict file still present (err=%v)", statErr)
	}
	if want := "api → .dev.vars (rev 43)\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
}

func TestResolveTakeRemote(t *testing.T) {
	var body api.EnvWriteInput
	srv := newTestServer(t, resolveRoutes(func(w http.ResponseWriter, r *http.Request) {
		decodeWrite(t, r, &body)
		writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 43})
	}))
	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars), generatedWithLocal(t, 41))
	writeFile(t, conflictPath(dir, "api"), dotenv.RenderConflict(testAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"}))

	var out, errOut bytes.Buffer
	if _, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Take: "remote",
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	}); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if body.Values["A"] != "remote" {
		t.Errorf("values = %#v, want the remote side", body.Values)
	}
}

func TestResolveManual(t *testing.T) {
	var body api.EnvWriteInput
	routes := resolveRoutes(func(w http.ResponseWriter, r *http.Request) {
		decodeWrite(t, r, &body)
		writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 43})
	})
	routes["GET "+testEnvPath] = envGetHandler(42, map[string]string{"A": "old"})
	srv := newTestServer(t, routes)

	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars), generatedWithLocal(t, 41))
	writeFile(t, conflictPath(dir, "api"),
		"# coon conflict: app="+testAppID+" env=dev\nA=merged\nB=2\n")

	var out, errOut bytes.Buffer
	if _, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Manual: true,
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	}); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if body.ExpectedRevision != 42 {
		t.Errorf("expectedRevision = %d, want the current server revision 42", body.ExpectedRevision)
	}
	if body.Values["A"] != "merged" || body.Values["B"] != "2" {
		t.Errorf("values = %#v, want the merged file", body.Values)
	}
	want := dotenv.Render(testAppID, "dev", 43, map[string]string{"A": "merged", "B": "2"}, []string{"LOCAL_ONLY=1"})
	if got := readFile(t, filepath.Join(dir, project.FileTypeDevVars)); got != want {
		t.Errorf("generated file = %q, want %q", got, want)
	}
}

func TestResolveManualUnresolvedMarkers(t *testing.T) {
	var called bool
	routes := resolveRoutes(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 43})
	})
	routes["GET "+testEnvPath] = envGetHandler(42, nil)
	srv := newTestServer(t, routes)

	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars), generatedWithLocal(t, 41))
	writeFile(t, conflictPath(dir, "api"), dotenv.RenderConflict(testAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"}))

	var out, errOut bytes.Buffer
	_, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Manual: true,
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err == nil {
		t.Fatal("Resolve of a file with markers = nil error")
	}
	if want := "unresolved markers remain at line 2"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if called {
		t.Error("PUT was sent despite unresolved markers")
	}
}

func TestResolveConflictAgain(t *testing.T) {
	routes := resolveRoutes(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{"code": "CONFLICT", "message": "revision mismatch"},
		})
	})
	routes["GET "+testEnvPath] = envGetHandler(44, map[string]string{"A": "newer"})
	srv := newTestServer(t, routes)

	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars), generatedWithLocal(t, 41))
	writeFile(t, conflictPath(dir, "api"), dotenv.RenderConflict(testAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"}))

	var out, errOut bytes.Buffer
	_, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Take: "local",
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	var conflictErr *ConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("error = %v, want a *ConflictError", err)
	}
	if want := "conflict: api diverged — resolve with: coon resolve api"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}

	want := dotenv.RenderConflict(testAppID, "dev", 42,
		map[string]string{"A": "local"}, 44, map[string]string{"A": "newer"})
	if got := readFile(t, conflictPath(dir, "api")); got != want {
		t.Errorf("conflict file = %q, want %q", got, want)
	}
}

func TestResolveNoConflictFile(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
	})
	dir := t.TempDir()
	writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, err := Resolve(ResolveOptions{
		Project: testConfig(), App: "api", Dir: dir, Take: "local",
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err == nil || !strings.Contains(err.Error(), "no conflict file for api") {
		t.Fatalf("error = %v", err)
	}
}

func TestOneOffPull(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath: envGetHandler(5, map[string]string{
			"A": "1", "B": "two words",
		}),
	})
	dir := t.TempDir()
	outPath := filepath.Join(dir, ".env.prod")

	var out bytes.Buffer
	res, err := OneOffPull(PullOptions{
		Project: testConfig(), App: "api", Env: "dev", Out: outPath,
		Client: api.NewClient(srv.URL), Writer: &out,
	})
	if err != nil {
		t.Fatalf("OneOffPull: %v", err)
	}
	if res.Revision != 5 {
		t.Errorf("result = %+v", res)
	}
	want := dotenv.Render(testAppID, "dev", 5, map[string]string{"A": "1", "B": "two words"}, nil)
	if got := readFile(t, outPath); got != want {
		t.Errorf("pulled file = %q, want %q", got, want)
	}
	if got, want := out.String(), "api → "+outPath+" (rev 5)\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(outPath)
		if statErr != nil {
			t.Fatalf("stat: %v", statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("mode = %o, want 600", perm)
		}
	}
}

func TestOneOffPullAdoptsExistingFile(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath: envGetHandler(5, map[string]string{
			"A": "1",
		}),
	})
	dir := t.TempDir()
	outPath := filepath.Join(dir, ".env.prod")
	writeFile(t, outPath, "KEEP_ME=local-only\n")

	var out bytes.Buffer
	_, err := OneOffPull(PullOptions{
		Project: testConfig(), App: "api", Env: "dev", Out: outPath,
		Client: api.NewClient(srv.URL), Writer: &out,
	})
	if err != nil {
		t.Fatalf("OneOffPull: %v", err)
	}
	want := dotenv.Render(testAppID, "dev", 5, map[string]string{"A": "1"},
		[]string{"KEEP_ME=local-only"})
	if got := readFile(t, outPath); got != want {
		t.Errorf("pulled file = %q, want %q", got, want)
	}
}

func TestOneOffPullUndeclaredApp(t *testing.T) {
	_, err := OneOffPull(PullOptions{
		Project: testConfig(), App: "ghost", Env: "dev", Out: "x.env",
		Client: api.NewClient("http://127.0.0.1:1"),
	})
	if err == nil || !strings.Contains(err.Error(), `NOT_FOUND app "ghost" is not declared in .coon`) {
		t.Fatalf("error = %v", err)
	}
}
