// Package config owns the global coon registry and the on-disk state
// locations from plans/07-cli-overview.md and plans/08-cli-config.md.
//
// State lives under os.UserConfigDir()/coon:
//
//	config.json          registry + default server (this file)
//	servers/<name>.json  per-server session (never touched by this package)
//	errors.jsonl         local failure log, one JSON line per failed command
//
// The registry never contains tokens.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

const (
	// dirName is the directory created under os.UserConfigDir().
	dirName = "coon"
	// registryFileName is the global registry file name.
	registryFileName = "config.json"
	// sessionsDirName holds one session file per server.
	sessionsDirName = "servers"
	// errorLogFileName is the local failure log (plans/07-cli-overview.md).
	errorLogFileName = "errors.jsonl"
	// registryVersion is the only registry schema version this CLI writes.
	registryVersion = 1

	dirMode  fs.FileMode = 0o700
	fileMode fs.FileMode = 0o600
)

// Registry is the global config file: the server list plus the default server.
type Registry struct {
	// Version is the schema version. Load normalises a missing value to 1.
	Version int `json:"version"`
	// DefaultServer is the server selected by `coon server use`.
	DefaultServer string `json:"defaultServer,omitempty"`
	// Servers is the registry, ordered as added.
	Servers []Server `json:"servers"`
}

// Server is one registry entry. It never holds a token.
type Server struct {
	// Name is the registry key, matching ^[a-z0-9][a-z0-9_-]{0,31}$.
	Name string `json:"name"`
	// URL is the server base URL: https unless the host is local.
	URL string `json:"url"`
}

// Dir returns the coon state directory: os.UserConfigDir()/coon.
//
// If the environment has no usable config directory, the path falls back to
// ./coon relative to the working directory rather than failing every command.
func Dir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	return filepath.Join(base, dirName)
}

// ConfigPath returns the global registry path.
func ConfigPath() string { return filepath.Join(Dir(), registryFileName) }

// SessionPath returns the session file path for a server.
func SessionPath(name string) string {
	return filepath.Join(Dir(), sessionsDirName, name+".json")
}

// ErrorLogPath returns the local failure-log path (internal/errlog writes it).
func ErrorLogPath() string { return filepath.Join(Dir(), errorLogFileName) }

// Load reads the global registry. A missing file is not an error: it yields an
// empty registry. A corrupt file yields *InvalidError and is left untouched —
// the CLI never auto-repairs or resets the registry (no data loss).
func Load() (*Registry, error) {
	path := ConfigPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &Registry{Version: registryVersion, Servers: []Server{}}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(raw, path)
}

// Parse decodes registry JSON. path only appears in error messages.
func Parse(raw []byte, path string) (*Registry, error) {
	var r Registry
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, &InvalidError{Path: path, Err: err}
	}
	if r.Version == 0 {
		r.Version = registryVersion
	}
	if r.Servers == nil {
		r.Servers = []Server{}
	}
	return &r, nil
}

// Save writes the registry atomically: a temp file in the same directory,
// chmod 0600 (no-op on Windows), then rename. The directory is created with
// mode 0700 when absent. URLs are written in canonical form (no trailing
// slash), so a hand-edited registry is normalised on the next save.
func Save(r *Registry) error {
	if r == nil {
		return errors.New("save config: nil registry")
	}
	path := ConfigPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}
	if r.Version == 0 {
		r.Version = registryVersion
	}
	for i := range r.Servers {
		r.Servers[i].URL = trimTrailingSlash(r.Servers[i].URL)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(path, data, fileMode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// InvalidError reports a config.json that could not be parsed. Callers surface
// it and stop; the file is never rewritten or reset.
type InvalidError struct {
	// Path is the file that failed to parse.
	Path string
	// Err is the underlying decode error.
	Err error
}

// Error renders the message from plans/08-cli-config.md, with the path.
func (e *InvalidError) Error() string {
	return fmt.Sprintf("config.json invalid: %v (%s)", e.Err, e.Path)
}

// Unwrap exposes the underlying decode error.
func (e *InvalidError) Unwrap() error { return e.Err }

// Is matches ErrConfigInvalid so callers can branch without string matching.
func (e *InvalidError) Is(target error) bool { return target == ErrConfigInvalid }

// writeFileAtomic writes data to path via a temp file in the same directory and
// a rename, so a crash never leaves a partial file behind.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".coon-tmp-*")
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
	// Windows has no POSIX modes; Chmod there only toggles the read-only bit.
	if err := f.Chmod(mode); err != nil && runtime.GOOS != "windows" {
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
