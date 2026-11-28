package sync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/project"
)

const (
	testProjectID = "11111111-1111-1111-1111-111111111111"
	testAppID     = "22222222-2222-2222-2222-222222222222"
	testEnvID     = "33333333-3333-3333-3333-333333333333"
	testWebAppID  = "44444444-4444-4444-4444-444444444444"

	projectsPath = "/api/v1/projects"
)

// testEnvPath is the env endpoint for the default project/app/environment.
var testEnvPath = envAPIPath(testProjectID, testAppID, testEnvID)

// envAPIPath builds the env endpoint path for one triple.
func envAPIPath(projectID, appID, envID string) string {
	return projectsPath + "/" + projectID + "/apps/" + appID + "/envs/" + envID
}

// testConfig is a one-app .coon fixture.
func testConfig(apps ...project.App) *project.Config {
	if len(apps) == 0 {
		apps = []project.App{{Name: "api", ID: testAppID}}
	}
	return &project.Config{
		Version:      1,
		Server:       "home",
		Project:      project.Project{Name: "acme", ID: testProjectID},
		Apps:         apps,
		Environments: []project.Environment{{Name: "dev", FileType: project.FileTypeDevVars}},
	}
}

// defaultProjects answers GET /api/v1/projects with the one-project, one-app
// summary almost every test uses.
func defaultProjects() http.HandlerFunc {
	return projectsHandler("acme",
		[]api.AppRef{{ID: testAppID, Name: "api"}},
		[]api.EnvRef{{ID: testEnvID, Name: "dev", FileType: project.FileTypeDevVars}})
}

// projectsHandler serves a single project with the given apps and environments.
func projectsHandler(name string, apps []api.AppRef, envs []api.EnvRef) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, api.ProjectsListResponse{Projects: []api.ProjectSummary{{
			ID: testProjectID, Name: name, Apps: apps, Environments: envs,
		}}})
	}
}

// envGetHandler serves one env document.
func envGetHandler(rev int, values map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, api.EnvResponse{Revision: rev, Values: values})
	}
}

// envelope answers with a server error envelope.
func envelope(status int, code, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, map[string]any{
			"error": map[string]string{"code": code, "message": message},
		})
	}
}

// writeJSON renders a JSON response.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// newTestServer starts an httptest server keyed by ServeMux patterns.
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

// writeFile writes content to path.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readFile reads path.
func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// writeApp writes a .coon.<name> manifest and returns its path.
func writeApp(t *testing.T, dir, name, id string) string {
	t.Helper()
	path := filepath.Join(dir, project.AppFileName(name))
	writeFile(t, path, fmt.Sprintf(
		`{"version":1,"app":{"name":%q,"id":%q},"environment":"dev","fileType":".dev.vars"}`,
		name, id))
	return path
}
