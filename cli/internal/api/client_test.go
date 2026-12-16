package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testClient returns a client pointed at baseURL whose idle connections are
// closed when the test ends.
func testClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	c := NewClient(baseURL)
	t.Cleanup(c.HTTP.CloseIdleConnections)
	return c
}

// writeEnvelope writes a server error envelope with status.
func writeEnvelope(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, code, message)
}

func TestErrorStatusCodes(t *testing.T) {
	tests := []struct {
		code   string
		status int
	}{
		{"UNAUTHORIZED", http.StatusUnauthorized},
		{"FORBIDDEN", http.StatusForbidden},
		{"SLOT_NOT_FOUND", http.StatusForbidden},
		{"ACCOUNT_MISMATCH", http.StatusForbidden},
		{"VALIDATION", http.StatusUnprocessableEntity},
		{"NOT_FOUND", http.StatusNotFound},
		{"CONFLICT", http.StatusConflict},
		{"RATE_LIMITED", http.StatusTooManyRequests},
		{"OAUTH_FAILED", http.StatusBadRequest},
		{"BAD_STATE", http.StatusBadRequest},
		{"SERVER_ERROR", http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, tc.status, tc.code, "boom")
			}))
			defer srv.Close()

			err := testClient(t, srv.URL).Do(context.Background(), http.MethodPost, "/api/v1/x", map[string]string{"k": "v"}, nil)
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("want *api.Error, got %v", err)
			}
			if apiErr.Code != tc.code {
				t.Errorf("Code = %q, want %q", apiErr.Code, tc.code)
			}
			if got := apiErr.StatusCode(); got != tc.status {
				t.Errorf("StatusCode() = %d, want %d", got, tc.status)
			}
			if !strings.Contains(err.Error(), tc.code+": boom") {
				t.Errorf("error %q does not contain %q", err, tc.code+": boom")
			}

			var unauthorized *UnauthorizedError
			isUnauthorized := errors.As(err, &unauthorized)
			if tc.status == http.StatusUnauthorized && !isUnauthorized {
				t.Error("401 error is not wrapped in *UnauthorizedError")
			}
			if tc.status != http.StatusUnauthorized && isUnauthorized {
				t.Error("non-401 error is wrapped in *UnauthorizedError")
			}
		})
	}
}

func TestErrorDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"CONFLICT","message":"revision mismatch","details":{"currentRevision":12}}}`)
	}))
	defer srv.Close()

	err := testClient(t, srv.URL).Do(context.Background(), http.MethodPut, "/api/v1/x", nil, nil)
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *api.Error, got %v", err)
	}
	var details struct {
		CurrentRevision int `json:"currentRevision"`
	}
	if err := json.Unmarshal(apiErr.Details, &details); err != nil {
		t.Fatalf("decode details: %v", err)
	}
	if details.CurrentRevision != 12 {
		t.Errorf("currentRevision = %d, want 12", details.CurrentRevision)
	}
}

func TestNonEnvelopeErrorFallsBackToStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html>upstream is down</html>")
	}))
	defer srv.Close()

	err := testClient(t, srv.URL).Do(context.Background(), http.MethodGet, "/api/v1/config", nil, nil)
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *api.Error, got %v", err)
	}
	if apiErr.Code != "" {
		t.Errorf("Code = %q, want empty", apiErr.Code)
	}
	if apiErr.HTTPStatus != http.StatusBadGateway {
		t.Errorf("HTTPStatus = %d, want 502", apiErr.HTTPStatus)
	}
	if got := apiErr.StatusCode(); got != http.StatusBadGateway {
		t.Errorf("StatusCode() = %d, want 502", got)
	}
	if !strings.Contains(err.Error(), "server returned HTTP 502") {
		t.Errorf("error %q does not mention the status", err)
	}
	if strings.Contains(err.Error(), "upstream is down") {
		t.Errorf("error %q echoes the response body", err)
	}
}

func TestGETRetriedOnceOn5xx(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			writeEnvelope(w, http.StatusInternalServerError, "SERVER_ERROR", "boom")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"serverName":"coon"}`)
	}))
	defer srv.Close()

	var cfg Config
	if err := testClient(t, srv.URL).Do(context.Background(), http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if cfg.ServerName != "coon" {
		t.Errorf("ServerName = %q, want coon", cfg.ServerName)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("hits = %d, want 2 (one retry)", got)
	}
}

func TestGETRetriesAtMostOnce(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		writeEnvelope(w, http.StatusInternalServerError, "SERVER_ERROR", "boom")
	}))
	defer srv.Close()

	err := testClient(t, srv.URL).Do(context.Background(), http.MethodGet, "/api/v1/me", nil, nil)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "SERVER_ERROR" {
		t.Fatalf("want SERVER_ERROR, got %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("hits = %d, want 2 (exactly one retry)", got)
	}
}

func TestWritesNeverRetried(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				writeEnvelope(w, http.StatusInternalServerError, "SERVER_ERROR", "boom")
			}))
			defer srv.Close()

			err := testClient(t, srv.URL).Do(context.Background(), method, "/api/v1/x", map[string]string{"k": "v"}, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if got := atomic.LoadInt32(&hits); got != 1 {
				t.Errorf("hits = %d, want 1 (no retry)", got)
			}
		})
	}
}

func TestGETNotRetriedOn4xx(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		writeEnvelope(w, http.StatusNotFound, "NOT_FOUND", "no such project")
	}))
	defer srv.Close()

	err := testClient(t, srv.URL).Do(context.Background(), http.MethodGet, "/api/v1/x", nil, nil)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" {
		t.Fatalf("want NOT_FOUND, got %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("hits = %d, want 1 (4xx is not retried)", got)
	}
}

// failingTransport counts attempts and always fails like an unreachable server.
type failingTransport struct {
	hits *int32
}

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	atomic.AddInt32(f.hits, 1)
	return nil, errors.New("dial tcp: connection refused")
}

func TestNetworkRetryGETOnly(t *testing.T) {
	tests := []struct {
		method string
		want   int32
	}{
		{http.MethodGet, 2},
		{http.MethodPost, 1},
		{http.MethodPut, 1},
	}
	for _, tc := range tests {
		t.Run(tc.method, func(t *testing.T) {
			var hits int32
			c := NewClient("http://127.0.0.1:1")
			c.HTTP = &http.Client{Timeout: DefaultTimeout, Transport: &retryTransport{base: failingTransport{hits: &hits}}}
			if err := c.Do(context.Background(), tc.method, "/api/v1/x", nil, nil); err == nil {
				t.Fatal("want an error")
			}
			if got := atomic.LoadInt32(&hits); got != tc.want {
				t.Errorf("attempts = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestGetConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/config" {
			t.Errorf("path = %q, want /api/v1/config", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"serverName":"acme","apiVersion":"v1","githubClientId":"client-id"}`)
	}))
	defer srv.Close()

	cfg, err := testClient(t, srv.URL).GetConfig(context.Background())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if cfg.ServerName != "acme" || cfg.APIVersion != "v1" || cfg.GitHubClientID != "client-id" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestGetConfigVersionMismatch(t *testing.T) {
	for _, version := range []string{"v2", ""} {
		t.Run("version="+version, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"serverName":"acme","apiVersion":%q,"githubClientId":"cid"}`, version)
			}))
			defer srv.Close()

			_, err := testClient(t, srv.URL).GetConfig(context.Background())
			var mismatch *VersionMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("want *VersionMismatchError, got %v", err)
			}
			if mismatch.Found != version {
				t.Errorf("Found = %q, want %q", mismatch.Found, version)
			}
			if !strings.Contains(err.Error(), "unsupported, upgrade coon") {
				t.Errorf("error %q does not carry the upgrade hint", err)
			}
		})
	}
}

func TestAuthorizationHeaderOnlyWithToken(t *testing.T) {
	tests := []struct {
		name      string
		token     string
		wantValue string
	}{
		{"no token", "", ""},
		{"token", "session-token", "Bearer session-token"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(chan http.Header, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				headers <- r.Header.Clone()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"user":{"id":"1","email":"a@b.com","role":"user"},"scopes":[]}`)
			}))
			defer srv.Close()

			c := testClient(t, srv.URL)
			c.Token = tc.token
			if _, err := c.Me(context.Background()); err != nil {
				t.Fatalf("Me: %v", err)
			}
			got := <-headers
			if tc.token == "" {
				if values := got.Values("Authorization"); len(values) != 0 {
					t.Errorf("Authorization header present without a token: %q", values)
				}
				return
			}
			if value := got.Get("Authorization"); value != tc.wantValue {
				t.Errorf("Authorization = %q, want %q", value, tc.wantValue)
			}
		})
	}
}

func TestVerboseLoggingRedactsSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	var buf strings.Builder
	c := testClient(t, srv.URL)
	c.Token = "super-secret-token"
	c.Logf = func(format string, args ...any) {
		fmt.Fprintf(&buf, format+"\n", args...)
	}

	if _, err := c.Me(context.Background()); err != nil {
		t.Fatalf("Me: %v", err)
	}
	putBody := map[string]any{
		"expectedRevision": 7,
		"values":           map[string]string{"API_KEY": "sk-live-secret", "DB_PASS": "hunter2"},
	}
	if err := c.Do(context.Background(), http.MethodPut, "/api/v1/projects/p/apps/a/envs/e", putBody, nil); err != nil {
		t.Fatalf("PUT: %v", err)
	}
	postBody := map[string]string{"state": "state-value-should-not-log"}
	if err := c.Do(context.Background(), http.MethodPost, "/api/v1/oauth/start", postBody, nil); err != nil {
		t.Fatalf("POST: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "GET /api/v1/me → 200") {
		t.Errorf("verbose output missing the GET line:\n%s", out)
	}
	if !strings.Contains(out, "authorization=Bearer redacted") {
		t.Errorf("verbose output does not report the redacted credential:\n%s", out)
	}
	if strings.Contains(out, "super-secret-token") {
		t.Errorf("verbose output leaks the token:\n%s", out)
	}
	if strings.Contains(out, "sk-live-secret") || strings.Contains(out, "hunter2") {
		t.Errorf("verbose output leaks values:\n%s", out)
	}
	if !strings.Contains(out, "<redacted 2 keys>") {
		t.Errorf("PUT body was not summarised by key count:\n%s", out)
	}
	if strings.Contains(out, "state-value-should-not-log") {
		t.Errorf("non-values body was logged:\n%s", out)
	}
	if !strings.Contains(out, "<redacted body>") {
		t.Errorf("non-values body was not hidden:\n%s", out)
	}
}

func TestDecodesEmptySuccessBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	var out struct {
		OK bool `json:"ok"`
	}
	if err := testClient(t, srv.URL).Do(context.Background(), http.MethodPost, "/api/v1/x", nil, &out); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if out.OK {
		t.Error("out was populated from an empty body")
	}
}

func TestOAuthEndpointsEncodeSpecFields(t *testing.T) {
	type captured struct {
		method string
		path   string
		body   map[string]any
	}
	got := make(chan captured, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- captured{method: r.Method, path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"tok","expiresAt":1730000000000,"user":{"id":"u1","email":"a@b.com","role":"user"}}`)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	if err := c.OAuthStart(context.Background(), "the-state", "the-challenge", "http://127.0.0.1:51789/callback"); err != nil {
		t.Fatalf("OAuthStart: %v", err)
	}
	start := <-got
	if start.method != http.MethodPost || start.path != "/api/v1/oauth/start" {
		t.Errorf("start = %s %s", start.method, start.path)
	}
	if start.body["state"] != "the-state" || start.body["codeChallenge"] != "the-challenge" {
		t.Errorf("start body = %v", start.body)
	}
	if start.body["redirectUri"] != "http://127.0.0.1:51789/callback" {
		t.Errorf("start redirect = %v", start.body["redirectUri"])
	}
	if len(start.body) != 3 {
		t.Errorf("start body has unexpected fields: %v", start.body)
	}

	login, err := c.OAuthCallback(context.Background(), "the-code", "the-verifier", "the-state")
	if err != nil {
		t.Fatalf("OAuthCallback: %v", err)
	}
	callback := <-got
	if callback.method != http.MethodPost || callback.path != "/api/v1/oauth/callback" {
		t.Errorf("callback = %s %s", callback.method, callback.path)
	}
	if callback.body["code"] != "the-code" || callback.body["codeVerifier"] != "the-verifier" || callback.body["state"] != "the-state" {
		t.Errorf("callback body = %v", callback.body)
	}
	if login.Token != "tok" || login.ExpiresAt != 1730000000000 || login.User.Email != "a@b.com" || login.User.Role != "user" {
		t.Errorf("unexpected login response: %+v", login)
	}
}

func TestLogoutAndMeUseSpecPaths(t *testing.T) {
	tests := []struct {
		name   string
		call   func(c *Client, ctx context.Context) error
		method string
		path   string
	}{
		{
			name:   "logout",
			call:   func(c *Client, ctx context.Context) error { return c.Logout(ctx) },
			method: http.MethodPost, path: "/api/v1/auth/logout",
		},
		{
			name:   "me",
			call:   func(c *Client, ctx context.Context) error { _, err := c.Me(ctx); return err },
			method: http.MethodGet, path: "/api/v1/me",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan [2]string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen <- [2]string{r.Method, r.URL.Path}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"user":{"id":"u1"},"scopes":[{"projectId":"p1","projectName":"acme","canRead":true,"canWrite":false,"appIds":["a1"]}]}`)
			}))
			defer srv.Close()

			c := testClient(t, srv.URL)
			if err := tc.call(c, context.Background()); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			got := <-seen
			if got[0] != tc.method || got[1] != tc.path {
				t.Errorf("request = %s %s, want %s %s", got[0], got[1], tc.method, tc.path)
			}
		})
	}
}

func TestMeDecodesScopes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"user":{"id":"u1","email":"a@b.com","role":"admin"},"scopes":[{"projectId":"p1","projectName":"acme","canRead":true,"canWrite":true,"appIds":[]}]}`)
	}))
	defer srv.Close()

	me, err := testClient(t, srv.URL).Me(context.Background())
	if err != nil {
		t.Fatalf("Me: %v", err)
	}
	if me.User.Role != "admin" || len(me.Scopes) != 1 {
		t.Fatalf("unexpected me response: %+v", me)
	}
	scope := me.Scopes[0]
	if scope.ProjectID != "p1" || scope.ProjectName != "acme" || !scope.CanRead || !scope.CanWrite || len(scope.AppIDs) != 0 {
		t.Errorf("unexpected scope: %+v", scope)
	}
}

// TestOAuthCallbackRaisesShortClientTimeout proves the callback POST runs with
// OAuthPostTimeout even when the client carries a shorter http.Client.Timeout:
// http.Client.Timeout would otherwise cut the request off first regardless of
// any longer context deadline. The paired Me call shows the short timeout
// still governs every other endpoint.
func TestOAuthCallbackRaisesShortClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"tok","expiresAt":1730000000000,"user":{"id":"u1","email":"a@b.com","role":"user"}}`)
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, HTTP: &http.Client{Timeout: 5 * time.Millisecond}}
	if _, err := c.OAuthCallback(context.Background(), "code", "verifier", "state"); err != nil {
		t.Fatalf("OAuthCallback blocked by the short client timeout: %v", err)
	}
	if _, err := c.Me(context.Background()); err == nil {
		t.Error("Me unexpectedly beat the 5ms timeout — the raise leaked beyond the callback")
	}
}
