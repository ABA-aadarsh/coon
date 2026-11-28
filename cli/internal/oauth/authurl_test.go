package oauth

import (
	"net/url"
	"strings"
	"testing"
)

func TestAuthURL(t *testing.T) {
	raw := AuthURL("client.apps.googleusercontent.com", DefaultPort, "the-state")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	if u.Scheme != "https" || u.Host != "accounts.google.com" || u.Path != "/o/oauth2/v2/auth" {
		t.Errorf("authorize endpoint = %s://%s%s", u.Scheme, u.Host, u.Path)
	}

	want := map[string]string{
		"client_id":     "client.apps.googleusercontent.com",
		"redirect_uri":  "http://127.0.0.1:51789/callback",
		"response_type": "code",
		"scope":         "openid email profile",
		"state":         "the-state",
	}
	q := u.Query()
	for key, value := range want {
		if got := q.Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
	if got := len(q); got != len(want) {
		t.Errorf("query has %d params, want %d: %v", got, len(want), q)
	}
}

func TestRedirectURI(t *testing.T) {
	if got := RedirectURI(8080); got != "http://127.0.0.1:8080/callback" {
		t.Errorf("RedirectURI(8080) = %q", got)
	}
}

func TestPages(t *testing.T) {
	tests := []struct {
		name string
		page []byte
		want []string
	}{
		{
			name: "success",
			page: SuccessPage(),
			want: []string{"Login complete. You can close this window and return to your terminal."},
		},
		{
			name: "state mismatch",
			page: StateMismatchPage(),
			want: []string{"state mismatch, abort login"},
		},
		{
			name: "not found",
			page: NotFoundPage(),
			want: []string{"not found"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := string(tc.page)
			if !strings.Contains(body, "<!doctype html>") {
				t.Error("page is not HTML")
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("page does not contain %q:\n%s", want, body)
				}
			}
			if strings.Contains(strings.ToLower(body), "<script") {
				t.Error("page contains JavaScript")
			}
		})
	}
}
