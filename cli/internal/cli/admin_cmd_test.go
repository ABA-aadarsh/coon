package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/coon/cli/internal/api"
)

// adminEnv prepares an isolated registry with one server ("home") and a live
// session, so the admin commands run against srvURL.
func adminEnv(t *testing.T, srvURL string) {
	t.Helper()
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", srvURL)
	saveTestSession(t, "home", liveSession("test-token", "admin@b.com", "admin"))
}

func TestAdminSlotAddAndList(t *testing.T) {
	var (
		gotAuth   string
		gotCreate map[string]any
	)
	slotsBody := `{"slots":[{"id":"u9","email":"a@b.com","name":null,"role":"user","claimed":false,"createdAt":1704067200000}]}`
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/admin/slots": func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			decodeBody(t, r, &gotCreate)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"u9","email":"a@b.com","name":null,"role":"user","createdAt":1704067200000,"updatedAt":1704067200000}`)
		},
		"GET /api/v1/admin/slots": jsonHandler(slotsBody),
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "slot", "add", "a@b.com")
	if code != ExitOK {
		t.Fatalf("slot add exit = %d (stderr: %s)", code, stderr)
	}
	if want := "created slot a@b.com\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if gotAuth != "Bearer test-token" {
		t.Errorf("Authorization = %q, want the session bearer", gotAuth)
	}
	if gotCreate["email"] != "a@b.com" {
		t.Errorf("slot create body = %v", gotCreate)
	}

	stdout, stderr, code = run(t, "admin", "slot", "list")
	if code != ExitOK {
		t.Fatalf("slot list exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"user", "claimed", "role", "created", "a@b.com", "no", "user", "2024-01-01"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("slot list %q missing %q", stdout, want)
		}
	}

	stdout, _, code = run(t, "admin", "slot", "list", "--json")
	if code != ExitOK {
		t.Fatalf("slot list --json exit = %d", code)
	}
	var slots api.SlotsResponse
	if err := json.Unmarshal([]byte(stdout), &slots); err != nil {
		t.Fatalf("--json output is not JSON: %v (%q)", err, stdout)
	}
	if len(slots.Slots) != 1 || slots.Slots[0].Email != "a@b.com" {
		t.Errorf("--json slots = %+v", slots)
	}
}

func TestAdminSlotAddWithGitHubLogin(t *testing.T) {
	var gotCreate map[string]any
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/admin/slots": func(w http.ResponseWriter, r *http.Request) {
			decodeBody(t, r, &gotCreate)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"u10","email":null,"githubLogin":"octocat","name":null,"role":"user","claimed":false,"createdAt":1704067200000}`)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "slot", "add", "octocat")
	if code != ExitOK {
		t.Fatalf("slot add exit = %d (stderr: %s)", code, stderr)
	}
	if want := "created slot octocat\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if gotCreate["githubLogin"] != "octocat" {
		t.Errorf("slot create body = %v", gotCreate)
	}
	if _, present := gotCreate["email"]; present {
		t.Errorf("slot create body must not carry an email: %v", gotCreate)
	}
}

func TestAdminSlotRemoveAndResetResolveEmail(t *testing.T) {
	var deletedPath, resetPath string
	slotsBody := `{"slots":[{"id":"u9","email":"a@b.com","role":"user","claimed":true,"createdAt":0}]}`
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/slots": jsonHandler(slotsBody),
		"DELETE /api/v1/admin/slots/u9": func(w http.ResponseWriter, r *http.Request) {
			deletedPath = r.URL.Path
			jsonHandler(`{"ok":true}`)(w, r)
		},
		"POST /api/v1/admin/slots/u9/reset": func(w http.ResponseWriter, r *http.Request) {
			resetPath = r.URL.Path
			jsonHandler(`{"ok":true}`)(w, r)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "slot", "remove", "a@b.com")
	if code != ExitOK || stdout != "deleted slot a@b.com\n" {
		t.Errorf("slot remove = %q (exit %d, stderr %s)", stdout, code, stderr)
	}
	if deletedPath != "/api/v1/admin/slots/u9" {
		t.Errorf("delete path = %q", deletedPath)
	}

	stdout, stderr, code = run(t, "admin", "slot", "reset", "a@b.com")
	if code != ExitOK || stdout != "reset slot a@b.com\n" {
		t.Errorf("slot reset = %q (exit %d, stderr %s)", stdout, code, stderr)
	}
	if resetPath != "/api/v1/admin/slots/u9/reset" {
		t.Errorf("reset path = %q", resetPath)
	}
}

func TestAdminProjectCreateAndList(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/admin/projects": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			decodeBody(t, r, &body)
			if body["name"] != "acme" {
				t.Errorf("create body = %v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"p1","name":"acme","createdAt":0,"updatedAt":0}`)
		},
		"GET /api/v1/admin/projects": jsonHandler(`{"projects":[{"id":"p1","name":"acme","createdAt":0,"updatedAt":0}]}`),
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "project", "create", "acme")
	if code != ExitOK {
		t.Fatalf("project create exit = %d (stderr: %s)", code, stderr)
	}
	if want := "created project acme (p1)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	stdout, stderr, code = run(t, "admin", "project", "list")
	if code != ExitOK {
		t.Fatalf("project list exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"name", "id", "acme", "p1"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("project list %q missing %q", stdout, want)
		}
	}
}

func TestAdminProjectListForbidden(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/projects": envelopeHandler(http.StatusForbidden, "FORBIDDEN", "admins only"),
	})
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "project", "list")
	if code != ExitForbidden {
		t.Errorf("exit = %d, want %d", code, ExitForbidden)
	}
	if !strings.Contains(stderr, "FORBIDDEN admins only") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAdminProjectCreateConflict(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/admin/projects": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"CONFLICT","message":"name exists","details":{"reason":"name_exists"}}}`)
		},
	})
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "project", "create", "acme")
	if code != ExitConflict {
		t.Errorf("exit = %d, want %d", code, ExitConflict)
	}
	if want := "error: CONFLICT name exists (reason=name_exists)\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestAdminProjectDeleteUnknown(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/projects": jsonHandler(`{"projects":[]}`),
	})
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "project", "delete", "ghost")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, `NOT_FOUND no project "ghost"`) {
		t.Errorf("stderr = %q", stderr)
	}
}

// scopeRoutes serves the lookups `admin scope` needs plus the write endpoint.
func scopeRoutes(setScope http.HandlerFunc) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /api/v1/admin/slots": jsonHandler(
			`{"slots":[{"id":"u1","email":"a@b.com","role":"user","claimed":true,"createdAt":0}]}`),
		"GET /api/v1/admin/projects": jsonHandler(
			`{"projects":[{"id":"p1","name":"acme","createdAt":0,"updatedAt":0}]}`),
		"GET /api/v1/projects": jsonHandler(
			`{"projects":[{"id":"p1","name":"acme","apps":[{"id":"a1","name":"api"}],` +
				`"environments":[{"id":"e1","name":"dev","fileType":".dev.vars"}]}]}`),
		"GET /api/v1/admin/scopes": jsonHandler(
			`{"scopes":[{"id":"s1","userId":"u1","projectId":"p1","canRead":true,"canWrite":false,` +
				`"appIds":[],"userEmail":"a@b.com","projectName":"acme"}]}`),
		"PUT /api/v1/admin/scopes": setScope,
	}
}

func TestAdminScopeSetResolvesApps(t *testing.T) {
	var gotBody map[string]any
	routes := scopeRoutes(func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r, &gotBody)
		jsonHandler(`{"id":"s1","userId":"u1","projectId":"p1","canRead":true,"canWrite":true,"appIds":["a1"]}`)(w, r)
	})
	srv := newTestServer(t, routes)
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "scope", "set", "a@b.com", "acme",
		"--read", "--write", "--apps", "api")
	if code != ExitOK {
		t.Fatalf("scope set exit = %d (stderr: %s)", code, stderr)
	}
	if want := "set scope a@b.com on acme (r/w: api)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if gotBody["userId"] != "u1" || gotBody["projectId"] != "p1" {
		t.Errorf("scope body = %v", gotBody)
	}
	if gotBody["canRead"] != true || gotBody["canWrite"] != true {
		t.Errorf("scope flags = %v", gotBody)
	}
	appIDs, _ := gotBody["appIds"].([]any)
	if len(appIDs) != 1 || appIDs[0] != "a1" {
		t.Errorf("appIds = %v, want the resolved id", gotBody["appIds"])
	}

	stdout, stderr, code = run(t, "admin", "scope", "list")
	if code != ExitOK {
		t.Fatalf("scope list exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"a@b.com", "acme", "r", "all"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("scope list %q missing %q", stdout, want)
		}
	}
}

func TestAdminScopeSetValidationError(t *testing.T) {
	routes := scopeRoutes(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":{"code":"VALIDATION","message":"validation failed",`+
			`"details":[{"path":"appIds","message":"unknown app"}]}}`)
	})
	srv := newTestServer(t, routes)
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "scope", "set", "a@b.com", "acme", "--read")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if want := "error: VALIDATION validation failed (appIds: unknown app)\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestAdminScopeSetForbidden(t *testing.T) {
	routes := scopeRoutes(envelopeHandler(http.StatusForbidden, "FORBIDDEN", "not your project"))
	srv := newTestServer(t, routes)
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "scope", "set", "a@b.com", "acme", "--read")
	if code != ExitForbidden {
		t.Errorf("exit = %d, want %d", code, ExitForbidden)
	}
	if !strings.Contains(stderr, "FORBIDDEN not your project") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAdminScopeSetRequiresAFlag(t *testing.T) {
	routes := scopeRoutes(jsonHandler(`{}`))
	srv := newTestServer(t, routes)
	adminEnv(t, srv.URL)

	_, stderr, code := run(t, "admin", "scope", "set", "a@b.com", "acme")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "at least one of --read or --write") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAdminAuditJSON(t *testing.T) {
	var gotQuery string
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/audit": func(w http.ResponseWriter, r *http.Request) {
			gotQuery = r.URL.RawQuery
			jsonHandler(`{"events":[{"id":"ev1","at":1704067200000,"actorEmail":"admin@b.com",`+
				`"actorId":"u1","action":"env.write","projectId":"p1","appId":null,`+
				`"environmentId":null,"meta":{"revision":7},"ip":null}],"nextOffset":null}`)(w, r)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "audit",
		"--since", "2026-01-01T00:00:00Z", "--limit", "10", "--json")
	if code != ExitOK {
		t.Fatalf("audit exit = %d (stderr: %s)", code, stderr)
	}
	var audit api.AuditResponse
	if err := json.Unmarshal([]byte(stdout), &audit); err != nil {
		t.Fatalf("--json output is not JSON: %v (%q)", err, stdout)
	}
	if len(audit.Events) != 1 || audit.Events[0].Action != "env.write" {
		t.Errorf("audit = %+v", audit)
	}
	for _, want := range []string{"since=2026-01-01T00%3A00%3A00Z", "limit=10"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("audit query %q missing %q", gotQuery, want)
		}
	}
}

func TestAdminAuditHumanOutput(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/audit": jsonHandler(
			`{"events":[{"id":"ev1","at":1704067200000,"actorEmail":"admin@b.com","actorId":"u1",` +
				`"action":"env.write","projectId":"p1","meta":{"revision":7}}],"nextOffset":null}`),
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "audit")
	if code != ExitOK {
		t.Fatalf("audit exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"time", "actor", "action", "admin@b.com", "env.write", `{"revision":7}`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("audit output %q missing %q", stdout, want)
		}
	}
}

func TestAdminAdminsAppAndEnvCommands(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/admins": jsonHandler(
			`{"admins":[{"id":"u1","email":"admin@b.com","name":null,"role":"admin","createdAt":0,"updatedAt":0}]}`),
		"GET /api/v1/admin/projects": jsonHandler(
			`{"projects":[{"id":"p1","name":"acme","createdAt":0,"updatedAt":0}]}`),
		"POST /api/v1/admin/projects/p1/apps": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"a1","projectId":"p1","name":"api","createdAt":0,"updatedAt":0}`)
		},
		"POST /api/v1/admin/projects/p1/environments": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			decodeBody(t, r, &body)
			if body["name"] != "prod" || body["fileType"] != ".env" {
				t.Errorf("environment body = %v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"e1","projectId":"p1","name":"prod","fileType":".env","createdAt":0,"updatedAt":0}`)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "admins", "list")
	if code != ExitOK {
		t.Fatalf("admins list exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"admin@b.com", "admin"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("admins list %q missing %q", stdout, want)
		}
	}

	stdout, stderr, code = run(t, "admin", "app", "create", "acme", "api")
	if code != ExitOK {
		t.Fatalf("app create exit = %d (stderr: %s)", code, stderr)
	}
	if want := "created app acme/api (a1)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	stdout, stderr, code = run(t, "admin", "env", "create", "acme", "prod", "--file-type", ".env")
	if code != ExitOK {
		t.Fatalf("env create exit = %d (stderr: %s)", code, stderr)
	}
	if want := "created environment acme/prod (.env)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	_, stderr, code = run(t, "admin", "env", "create", "acme", "prod", "--file-type", ".env.local")
	if code != ExitFailure {
		t.Errorf("bad file type exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, `--file-type must be ".env" or ".dev.vars"`) {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAdminRequiresSession(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")

	_, stderr, code := run(t, "admin", "slot", "list")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "not logged in — run: coon login") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAdminExpiredSession(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "http://127.0.0.1:1")
	saveTestSession(t, "home", &Session{Token: "tok", ExpiresAt: 1, User: api.User{Email: "a@b.com", Role: "admin"}})

	_, stderr, code := run(t, "admin", "slot", "list")
	if code != ExitAuth {
		t.Errorf("exit = %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(stderr, "session expired — run: coon login") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestAuthHeaderNotLeakedToStdout(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/admin/slots": jsonHandler(`{"slots":[]}`),
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "admin", "slot", "list", "--verbose")
	if code != ExitOK {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	if strings.Contains(stdout, "test-token") {
		t.Errorf("stdout leaks the token: %q", stdout)
	}
	if strings.Contains(stderr, "test-token") {
		t.Errorf("stderr leaks the token: %q", stderr)
	}
	if !strings.Contains(stderr, "GET /api/v1/admin/slots → 200") {
		t.Errorf("verbose stderr has no request line: %q", stderr)
	}
}

func TestSplitList(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "  ", want: ""},
		{in: "api", want: "api"},
		{in: "api, web ,,worker", want: "api,web,worker"},
	}
	for _, tt := range tests {
		got := strings.Join(splitList(tt.in), ",")
		if got != tt.want {
			t.Errorf("splitList(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
