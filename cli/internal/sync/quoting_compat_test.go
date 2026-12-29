package sync

import (
	"bytes"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// quotingMixedValues is the 15-key boundary set from
// plans/sprint-2/01-sync-quoting-bug.md section 2.2. It covers bare values,
// spaces, #, query strings, base64, commas, single quotes, double quotes,
// backslashes, tabs, newlines, and a literal dollar.
func quotingMixedValues() map[string]string {
	return map[string]string{
		"APP_ENV":         "production",
		"PORT":            "8080",
		"API_BASE_URL":    "https://api.example.com/v1",
		"DATABASE_URL":    "postgres://appuser:s3cr3t@db.internal:5432/prod?sslmode=require&connect_timeout=5",
		"REDIS_URL":       "redis://cache.internal:6379/0?timeout=2s&retry=3",
		"APP_NAME":        "Acme Production API",
		"FEATURE_FLAGS":   "beta#internal",
		"TEMPLATE_PATH":   "$HOME/config/app.yaml",
		"WELCOME_MESSAGE": `say "hello" to prod`,
		"EMPTY_VALUE":     "",
		"SINGLE_QUOTE":    "it's production",
		"WINDOWS_PATH":    `C:\Users\app\config`,
		"AUTH_SECRET":     "abc+def/ghi==",
		"ENCODED_LIST":    "red,green,blue",
		"MULTILINE_CERT":  "line1\nline2\tindented",
	}
}

// TestSyncPushMixedQuotingRoundTrip locks the user-visible sync → file → push
// path for the 15 mixed values: the generated file must use the approved quote
// forms (single quotes for escape-hazard values, literal tab, escaped dollar),
// and push must send back every value byte for byte.
func TestSyncPushMixedQuotingRoundTrip(t *testing.T) {
	values := quotingMixedValues()

	var putBody api.EnvWriteInput
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET " + projectsPath: defaultProjects(),
		"GET " + testEnvPath:  envGetHandler(1, values),
		"PUT " + testEnvPath: func(w http.ResponseWriter, r *http.Request) {
			decodeWrite(t, r, &putBody)
			writeJSON(w, http.StatusOK, api.EnvWriteResponse{Revision: 2})
		},
	})
	dir := t.TempDir()
	appFile := writeApp(t, dir, "api", testAppID)
	path := filepath.Join(dir, project.FileTypeDevVars)
	client := api.NewClient(srv.URL)

	var syncOut, syncErr bytes.Buffer
	if _, code, err := Sync(SyncOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: client, Out: &syncOut, Err: &syncErr,
	}); err != nil || code != CodeOK {
		t.Fatalf("Sync: err=%v code=%d (stderr: %s)", err, code, syncErr.String())
	}

	wantFile := "# coon:managed app=" + testAppID + " env=dev rev=1\n" +
		dotenv.GeneratedLine + "\n" +
		"API_BASE_URL=https://api.example.com/v1\n" +
		"APP_ENV=production\n" +
		"APP_NAME=\"Acme Production API\"\n" +
		"AUTH_SECRET=\"abc+def/ghi==\"\n" +
		"DATABASE_URL=\"postgres://appuser:s3cr3t@db.internal:5432/prod?sslmode=require&connect_timeout=5\"\n" +
		"EMPTY_VALUE=\n" +
		"ENCODED_LIST=\"red,green,blue\"\n" +
		"FEATURE_FLAGS=\"beta#internal\"\n" +
		"MULTILINE_CERT=\"line1\\nline2\tindented\"\n" +
		"PORT=8080\n" +
		"REDIS_URL=\"redis://cache.internal:6379/0?timeout=2s&retry=3\"\n" +
		"SINGLE_QUOTE=\"it's production\"\n" +
		"TEMPLATE_PATH=\"\\$HOME/config/app.yaml\"\n" +
		"WELCOME_MESSAGE='say \"hello\" to prod'\n" +
		"WINDOWS_PATH='C:\\Users\\app\\config'\n"
	if got := readFile(t, path); got != wantFile {
		t.Fatalf("generated file = %q, want %q", got, wantFile)
	}

	var pushOut, pushErr bytes.Buffer
	if _, code, err := Push(PushOptions{
		Project: testConfig(), AppFiles: []string{appFile},
		Client: client, Out: &pushOut, Err: &pushErr,
	}); err != nil || code != CodeOK {
		t.Fatalf("Push: err=%v code=%d (stderr: %s)", err, code, pushErr.String())
	}
	if putBody.ExpectedRevision != 1 || putBody.Force {
		t.Errorf("PUT body = expectedRevision %d force %v, want 1 and false", putBody.ExpectedRevision, putBody.Force)
	}
	if !reflect.DeepEqual(putBody.Values, values) {
		for key, want := range values {
			if got := putBody.Values[key]; got != want {
				t.Errorf("PUT %s = %q, want %q", key, got, want)
			}
		}
		for key := range putBody.Values {
			if _, ok := values[key]; !ok {
				t.Errorf("PUT has unexpected key %q", key)
			}
		}
	}

	wantAfterPush := "# coon:managed app=" + testAppID + " env=dev rev=2\n" +
		wantFile[len("# coon:managed app="+testAppID+" env=dev rev=1\n"):]
	if got := readFile(t, path); got != wantAfterPush {
		t.Errorf("file after push = %q, want %q", got, wantAfterPush)
	}
	if want := "api → dev (rev 2)\n"; pushOut.String() != want {
		t.Errorf("push stdout = %q, want %q", pushOut.String(), want)
	}
}
