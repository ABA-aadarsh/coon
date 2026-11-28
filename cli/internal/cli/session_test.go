package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
)

func TestSessionRoundTrip(t *testing.T) {
	isolateConfig(t)
	want := &Session{
		Token:     "token-value-123",
		ExpiresAt: 1730000000000,
		User:      api.User{ID: "u-1", Email: "a@b.com", Role: "user"},
	}
	if err := SaveSession("home", want); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	got, err := LoadSession("home")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got == nil {
		t.Fatal("LoadSession returned nil")
	}
	if got.Token != want.Token || got.ExpiresAt != want.ExpiresAt || got.User != want.User {
		t.Errorf("session = %+v, want %+v", got, want)
	}

	// The file carries exactly the spec'd keys and nothing else
	// (plans/09-cli-auth.md).
	raw, err := os.ReadFile(config.SessionPath("home"))
	if err != nil {
		t.Fatalf("read session file: %v", err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("session file is not JSON: %v", err)
	}
	if len(probe) != 3 {
		t.Errorf("session JSON keys = %v, want token/expiresAt/user", keys(probe))
	}
	for _, key := range []string{"token", "expiresAt", "user"} {
		if _, ok := probe[key]; !ok {
			t.Errorf("session JSON missing %q", key)
		}
	}
	var user map[string]json.RawMessage
	if err := json.Unmarshal(probe["user"], &user); err != nil {
		t.Fatalf("decode user: %v", err)
	}
	for _, key := range []string{"id", "email", "role"} {
		if _, ok := user[key]; !ok {
			t.Errorf("session user missing %q", key)
		}
	}
}

func TestSessionFileMode(t *testing.T) {
	isolateConfig(t)
	if err := SaveSession("home", liveSession("tok", "a@b.com", "user")); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // Windows has no POSIX modes.
	}
	info, err := os.Stat(config.SessionPath("home"))
	if err != nil {
		t.Fatalf("stat session: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("session mode = %o, want 600", got)
	}
	dirInfo, err := os.Stat(filepath.Dir(config.SessionPath("home")))
	if err != nil {
		t.Fatalf("stat session dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("session dir mode = %o, want 700", got)
	}
}

func TestSessionSaveAtomic(t *testing.T) {
	isolateConfig(t)
	for i := 0; i < 2; i++ {
		if err := SaveSession("home", liveSession("tok", "a@b.com", "user")); err != nil {
			t.Fatalf("SaveSession #%d: %v", i+1, err)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(config.SessionPath("home")), ".coon-session-*"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

func TestSessionMissingFile(t *testing.T) {
	isolateConfig(t)
	sess, err := LoadSession("home")
	if err != nil {
		t.Fatalf("LoadSession(missing) error = %v, want nil", err)
	}
	if sess != nil {
		t.Errorf("LoadSession(missing) = %+v, want nil", sess)
	}
}

func TestSessionDelete(t *testing.T) {
	isolateConfig(t)
	if err := DeleteSession("home"); err != nil {
		t.Errorf("DeleteSession(missing) = %v, want nil", err)
	}
	if err := SaveSession("home", liveSession("tok", "a@b.com", "user")); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := DeleteSession("home"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := os.Stat(config.SessionPath("home")); !os.IsNotExist(err) {
		t.Errorf("session file survived delete (err = %v)", err)
	}
	if err := DeleteSession("home"); err != nil {
		t.Errorf("second DeleteSession = %v, want nil (idempotent)", err)
	}
}

func TestSessionCorruptFile(t *testing.T) {
	isolateConfig(t)
	path := config.SessionPath("home")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	corrupt := []byte("{not json")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := LoadSession("home")
	if err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("LoadSession(corrupt) error = %v, want a corrupt-file error", err)
	}
	// The file is never rewritten: the user re-runs login.
	after, readErr := os.ReadFile(path)
	if readErr != nil || string(after) != string(corrupt) {
		t.Errorf("corrupt session file was modified: %q (err = %v)", after, readErr)
	}
}

func TestSessionValid(t *testing.T) {
	now := time.UnixMilli(1730000000000)
	tests := []struct {
		name string
		sess *Session
		want bool
	}{
		{name: "nil", sess: nil, want: false},
		{name: "future", sess: &Session{Token: "t", ExpiresAt: now.UnixMilli() + 1}, want: true},
		{name: "exactly now", sess: &Session{Token: "t", ExpiresAt: now.UnixMilli()}, want: false},
		{name: "expired", sess: &Session{Token: "t", ExpiresAt: now.UnixMilli() - 1}, want: false},
		{name: "no token", sess: &Session{ExpiresAt: now.UnixMilli() + 1000}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.sess.Valid(now); got != tt.want {
				t.Errorf("Valid() = %v, want %v", got, tt.want)
			}
		})
	}
}

// keys returns a map's keys for error messages.
func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
