package sync

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// decodeWrite decodes a PUT body.
func decodeWrite(t *testing.T, r *http.Request, out *api.EnvWriteInput) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		t.Fatalf("decode PUT body: %v", err)
	}
}

// stagedFile is a generated file with a local section, as sync would leave it.
func stagedFile(t *testing.T, rev int) string {
	t.Helper()
	return "# coon:managed app=" + testAppID + " env=dev rev=" + itoa(rev) + "\n" +
		dotenv.GeneratedLine + "\n" +
		"A=1\n" +
		"B=\"x y\"\n" +
		"\n" +
		dotenv.LocalMarkerLine + "\n" +
		dotenv.BuildShadowComment("A", dotenv.SerializeValue("server"), rev) + "\n" +
		"A=local\n" +
		"LOCAL_ONLY=yes\n"
}

// itoa avoids importing strconv just for test fixtures.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestPushHappy(t *testing.T) {
	var (
		called bool
		body   api.EnvWriteInput
	)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath: func(w http.ResponseWriter, r *http.Request) {
			called = true
			decodeWrite(t, r, &body)
			writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 4})
		},
	})
	dir := t.TempDir()
	path := filepath.Join(dir, project.FileTypeDevVars)
	staged := stagedFile(t, 3)
	writeFile(t, path, staged)
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	results, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeOK || !called {
		t.Fatalf("code = %d, called = %v (stderr: %s)", code, called, errOut.String())
	}
	if len(results) != 1 || results[0].Revision != 4 {
		t.Errorf("results = %+v", results)
	}
	if body.ExpectedRevision != 3 || body.Force {
		t.Errorf("body = %+v, want expectedRevision 3 and force false", body)
	}
	wantValues := map[string]string{"A": "1", "B": "x y"}
	if len(body.Values) != len(wantValues) || body.Values["A"] != "1" || body.Values["B"] != "x y" {
		t.Errorf("values = %#v, want %#v (local keys must never be pushed)", body.Values, wantValues)
	}
	if want := "api → dev (rev 4)\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}

	wantFile := replaceHeaderLine(staged, dotenv.HeaderLine(testAppID, "dev", 4))
	if got := readFile(t, path); got != wantFile {
		t.Errorf("file = %q, want %q", got, wantFile)
	}
}

func TestPushMissingHeader(t *testing.T) {
	var called bool
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath: func(w http.ResponseWriter, _ *http.Request) {
			called = true
			writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 2})
		},
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars), "A=1\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeFailure {
		t.Errorf("code = %d, want %d", code, CodeFailure)
	}
	if called {
		t.Error("PUT was sent for a file without a managed header")
	}
	want := "error: api: " + notManagedMessage + "\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestPushConflictWritesConflictFile(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath:  envelope(http.StatusConflict, "CONFLICT", "revision mismatch"),
		"GET " + testEnvPath:  envGetHandler(42, map[string]string{"A": "remote"}),
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars),
		"# coon:managed app="+testAppID+" env=dev rev=41\n"+
			dotenv.GeneratedLine+"\n"+
			"A=local\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeConflict {
		t.Errorf("code = %d, want %d", code, CodeConflict)
	}
	if want := "conflict: api diverged — resolve with: coon resolve api\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}

	want := dotenv.RenderConflict(testAppID, "dev", 41,
		map[string]string{"A": "local"}, 42, map[string]string{"A": "remote"})
	if got := readFile(t, conflictPath(dir, "api")); got != want {
		t.Errorf("conflict file = %q, want %q", got, want)
	}
}

func TestPushConflictWithoutReadScope(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath:  envelope(http.StatusConflict, "CONFLICT", "revision mismatch"),
		"GET " + testEnvPath:  envelope(http.StatusForbidden, "FORBIDDEN", "write-only"),
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars),
		"# coon:managed app="+testAppID+" env=dev rev=41\n"+dotenv.GeneratedLine+"\nA=local\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeConflict {
		t.Errorf("code = %d, want %d", code, CodeConflict)
	}
	want := "conflict: api diverged; you lack read access — use 'coon push --force' to overwrite, or ask an admin\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if _, statErr := os.Stat(conflictPath(dir, "api")); !os.IsNotExist(statErr) {
		t.Errorf("conflict file written without read access (err=%v)", statErr)
	}
}

func TestPushWriteScopeForbidden(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath:  envelope(http.StatusForbidden, "FORBIDDEN", "no write"),
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars),
		"# coon:managed app="+testAppID+" env=dev rev=3\n"+dotenv.GeneratedLine+"\nA=1\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeForbidden {
		t.Errorf("code = %d, want %d", code, CodeForbidden)
	}
	if want := "error: api: no write scope (403)\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestPushForceFlag(t *testing.T) {
	var body api.EnvWriteInput
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath: func(w http.ResponseWriter, r *http.Request) {
			decodeWrite(t, r, &body)
			writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 9})
		},
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars),
		"# coon:managed app="+testAppID+" env=dev rev=3\n"+dotenv.GeneratedLine+"\nA=1\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile}, Force: true,
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil || code != CodeOK {
		t.Fatalf("Push: err=%v code=%d (stderr: %s)", err, code, errOut.String())
	}
	if !body.Force || body.ExpectedRevision != 3 {
		t.Errorf("body = %+v, want force true and the header revision", body)
	}
}

func TestPushHeaderMismatchRejected(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"PUT " + testEnvPath: func(w http.ResponseWriter, _ *http.Request) {
			t.Error("PUT was sent for a file with another app's header")
			writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 2})
		},
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, project.FileTypeDevVars),
		"# coon:managed app="+testWebAppID+" env=dev rev=3\n"+dotenv.GeneratedLine+"\nA=1\n")
	appFile := writeApp(t, dir, "api", testAppID)

	var out, errOut bytes.Buffer
	_, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: api.NewClient(srv.URL), Out: &out, Err: &errOut,
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if code != CodeFailure {
		t.Errorf("code = %d, want %d", code, CodeFailure)
	}
	if !strings.Contains(errOut.String(), notManagedMessage) {
		t.Errorf("stderr = %q", errOut.String())
	}
}
