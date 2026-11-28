package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
)

const (
	// sessionFileMode is the spec-locked mode for session files on unix
	// (plans/09-cli-auth.md). Windows has no POSIX modes.
	sessionFileMode fs.FileMode = 0o600
	// sessionDirMode matches the config directory mode.
	sessionDirMode fs.FileMode = 0o700
)

// Session is one server's stored login: the token, when it expires, and the
// identity it belongs to (plans/09-cli-auth.md). The JSON shape is exactly
// {"token", "expiresAt", "user"}; the token never appears in logs.
type Session struct {
	Token     string   `json:"token"`
	ExpiresAt int64    `json:"expiresAt"`
	User      api.User `json:"user"`
}

// Valid reports whether the session passes the local clock check. The server
// stays authoritative on every call.
func (s *Session) Valid(now time.Time) bool {
	return s != nil && s.Token != "" && s.ExpiresAt > now.UnixMilli()
}

// LoadSession reads the session for a server. A missing file yields (nil, nil):
// "never logged in" is a state, not an error. A corrupt file is an error and is
// left untouched — the user re-runs `coon login` instead of losing data here.
func LoadSession(name string) (*Session, error) {
	path := config.SessionPath(name)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read session for %s: %w", name, err)
	}
	var s Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("session file for %s is corrupt: %v (%s)", name, err, path)
	}
	return &s, nil
}

// SaveSession writes the session atomically (temp file in the same directory,
// then rename) with mode 0600 on unix and a 0700 directory, so a crash never
// leaves a partial or world-readable token on disk.
func SaveSession(name string, s *Session) error {
	if s == nil {
		return errors.New("save session: nil session")
	}
	path := config.SessionPath(name)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, sessionDirMode); err != nil {
		return fmt.Errorf("create session dir %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode session for %s: %w", name, err)
	}
	data = append(data, '\n')
	if err := writeSessionAtomic(path, data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// DeleteSession removes the session file. A missing file is not an error, so
// logout is idempotent.
func DeleteSession(name string) error {
	path := config.SessionPath(name)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}

// writeSessionAtomic writes data to path via a same-directory temp file and a
// rename.
func writeSessionAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".coon-session-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	// Removes the temp file on any early return; a no-op after the rename.
	defer func() { _ = os.Remove(tmp) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Chmod(sessionFileMode); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmp, path, err)
	}
	return nil
}
