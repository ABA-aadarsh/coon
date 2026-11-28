package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// isolate points os.UserConfigDir at a fresh temp directory, so tests never
// read or write the real user config.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return dir
}

func TestPaths(t *testing.T) {
	base := isolate(t)

	if got, want := Dir(), filepath.Join(base, "coon"); got != want {
		t.Errorf("Dir() = %q, want %q", got, want)
	}
	if got, want := ConfigPath(), filepath.Join(base, "coon", "config.json"); got != want {
		t.Errorf("ConfigPath() = %q, want %q", got, want)
	}
	if got, want := SessionPath("home"), filepath.Join(base, "coon", "servers", "home.json"); got != want {
		t.Errorf("SessionPath(home) = %q, want %q", got, want)
	}
}

func TestLoadMissingFile(t *testing.T) {
	isolate(t)

	r, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if r.Version != 1 {
		t.Errorf("Version = %d, want 1", r.Version)
	}
	if len(r.Servers) != 0 {
		t.Errorf("Servers = %v, want empty", r.Servers)
	}
	if r.DefaultServer != "" {
		t.Errorf("DefaultServer = %q, want empty", r.DefaultServer)
	}
	if _, err := os.Stat(ConfigPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load must not create the config file, stat err = %v", err)
	}
}

func TestRegistryLifecycle(t *testing.T) {
	isolate(t)

	r, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := Add(r, "home", "https://coon.example.com/"); err != nil {
		t.Fatalf("Add home: %v", err)
	}
	if err := Add(r, "dev", "http://127.0.0.1:8787"); err != nil {
		t.Fatalf("Add dev: %v", err)
	}
	if err := Add(r, "home", "https://other.example.com"); err == nil {
		t.Fatal("Add duplicate = nil, want error")
	}
	if got := r.Servers[0].URL; got != "https://coon.example.com" {
		t.Errorf("stored URL = %q, want trailing slash stripped", got)
	}
	if got := len(List(r)); got != 2 {
		t.Fatalf("List length = %d, want 2", got)
	}
	// List returns a copy.
	List(r)[0].Name = "mutated"
	if r.Servers[0].Name != "home" {
		t.Errorf("List returned an alias of the registry")
	}

	if err := Use(r, "dev"); err != nil {
		t.Fatalf("Use dev: %v", err)
	}
	if err := Use(r, "nope"); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("Use missing = %v, want ErrServerNotFound", err)
	}
	if err := Save(r); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	if reloaded.DefaultServer != "dev" {
		t.Errorf("DefaultServer = %q, want dev", reloaded.DefaultServer)
	}
	if len(reloaded.Servers) != 2 || reloaded.Servers[1].Name != "dev" {
		t.Errorf("Servers = %+v, want [home dev]", reloaded.Servers)
	}

	if err := Remove(reloaded, "dev"); err != nil {
		t.Fatalf("Remove dev: %v", err)
	}
	if reloaded.DefaultServer != "" {
		t.Errorf("DefaultServer = %q, want cleared when its server is removed", reloaded.DefaultServer)
	}
	if err := Remove(reloaded, "dev"); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("Remove missing = %v, want ErrServerNotFound", err)
	}
	if err := Save(reloaded); err != nil {
		t.Fatalf("Save after Remove: %v", err)
	}
}

func TestAddValidates(t *testing.T) {
	r := &Registry{Version: 1}
	tests := []struct {
		name    string
		srvName string
		url     string
		wantErr string
	}{
		{name: "bad name", srvName: "Home", url: "https://x.example.com", wantErr: "invalid name"},
		{name: "bad url", srvName: "home", url: "http://x.example.com", wantErr: "http is only allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Add(r, tt.srvName, tt.url)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Add() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
	if len(r.Servers) != 0 {
		t.Errorf("failed adds mutated the registry: %+v", r.Servers)
	}
}

func TestValidateName(t *testing.T) {
	tests := []struct {
		in    string
		valid bool
	}{
		{in: "home", valid: true},
		{in: "h", valid: true},
		{in: "coon-dev_2", valid: true},
		{in: strings.Repeat("a", 32), valid: true},
		{in: "", valid: false},
		{in: "Home", valid: false},
		{in: "-home", valid: false},
		{in: "home.", valid: false},
		{in: "ho me", valid: false},
		{in: strings.Repeat("a", 33), valid: false},
	}
	for _, tt := range tests {
		if err := ValidateName(tt.in); (err == nil) != tt.valid {
			t.Errorf("ValidateName(%q) error = %v, want valid=%v", tt.in, err, tt.valid)
		}
	}
}

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "https", in: "https://coon.example.com", want: "https://coon.example.com"},
		{name: "https trailing slash", in: "https://coon.example.com/", want: "https://coon.example.com"},
		{name: "https path", in: "https://coon.example.com/coon/", want: "https://coon.example.com/coon"},
		{name: "https port", in: "https://coon.example.com:8443", want: "https://coon.example.com:8443"},
		{name: "http localhost", in: "http://localhost:8787", want: "http://localhost:8787"},
		{name: "http localhost upper", in: "http://LOCALHOST:8787/", want: "http://LOCALHOST:8787"},
		{name: "http loopback", in: "http://127.0.0.1:8787/", want: "http://127.0.0.1:8787"},
		{name: "http remote", in: "http://coon.example.com", wantErr: "http is only allowed"},
		{name: "http loopback lookalike", in: "http://localhost.example.com", wantErr: "http is only allowed"},
		{name: "http other loopback", in: "http://127.0.0.2:8787", wantErr: "http is only allowed"},
		{name: "ftp", in: "ftp://coon.example.com", wantErr: "scheme must be https"},
		{name: "no scheme", in: "coon.example.com", wantErr: "missing host"},
		{name: "empty", in: "", wantErr: "empty"},
		{name: "spaces", in: " https://coon.example.com", wantErr: "spaces"},
		{name: "credentials", in: "https://u:p@coon.example.com", wantErr: "credentials"},
		{name: "query", in: "https://coon.example.com/?a=1", wantErr: "query or fragment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateURL(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ValidateURL(%q) error = %v, want it to contain %q", tt.in, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateURL(%q) error = %v, want nil", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ValidateURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSaveAtomicAndModes(t *testing.T) {
	isolate(t)

	r := &Registry{Version: 1, Servers: []Server{{Name: "home", URL: "https://coon.example.com"}}}
	for i := 0; i < 2; i++ {
		// Saving twice must succeed: rename replaces the existing file on every
		// supported OS.
		if err := Save(r); err != nil {
			t.Fatalf("Save #%d: %v", i+1, err)
		}
	}

	leftovers, err := filepath.Glob(filepath.Join(Dir(), ".coon-tmp-*"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}

	if runtime.GOOS == "windows" {
		return
	}
	fileInfo, err := os.Stat(ConfigPath())
	if err != nil {
		t.Fatalf("Stat config: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("config mode = %o, want 600", got)
	}
	dirInfo, err := os.Stat(Dir())
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("config dir mode = %o, want 700", got)
	}
}

func TestSaveNormalisesTrailingSlash(t *testing.T) {
	isolate(t)
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	handEdited := `{"version":1,"servers":[{"name":"home","url":"https://coon.example.com/"}]}`
	if err := os.WriteFile(ConfigPath(), []byte(handEdited), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	r, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := Save(r); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(ConfigPath())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), "example.com/\"") {
		t.Errorf("saved registry still has a trailing slash: %s", raw)
	}
}

func TestCorruptConfigKeepsFile(t *testing.T) {
	isolate(t)
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	corrupt := []byte("{not json")
	if err := os.WriteFile(ConfigPath(), corrupt, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	r, err := Load()
	if err == nil {
		t.Fatalf("Load() = %+v, want error", r)
	}
	if !errors.Is(err, ErrConfigInvalid) {
		t.Errorf("errors.Is(err, ErrConfigInvalid) = false, err = %v", err)
	}
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("error type = %T, want *InvalidError", err)
	}
	if !strings.Contains(err.Error(), "config.json invalid") {
		t.Errorf("message = %q, want it to contain %q", err, "config.json invalid")
	}
	if !strings.Contains(err.Error(), ConfigPath()) {
		t.Errorf("message = %q, want it to contain the path %q", err, ConfigPath())
	}

	after, err := os.ReadFile(ConfigPath())
	if err != nil {
		t.Fatalf("ReadFile after failed Load: %v", err)
	}
	if string(after) != string(corrupt) {
		t.Errorf("corrupt config was modified: %q", after)
	}
}

func TestResolveServerName(t *testing.T) {
	two := &Registry{
		Version:       1,
		DefaultServer: "work",
		Servers:       []Server{{Name: "home", URL: "https://a"}, {Name: "work", URL: "https://b"}},
	}
	single := &Registry{Version: 1, Servers: []Server{{Name: "home", URL: "https://a"}}}
	twoNoDefault := &Registry{Version: 1, Servers: []Server{{Name: "home", URL: "https://a"}, {Name: "work", URL: "https://b"}}}

	tests := []struct {
		name          string
		registry      *Registry
		flag          string
		projectServer string
		want          string
		wantErr       error
	}{
		{name: "flag wins", registry: two, flag: "home", projectServer: "work", want: "home"},
		{name: "project beats default", registry: two, projectServer: "home", want: "home"},
		{name: "default", registry: two, want: "work"},
		{name: "single server", registry: single, want: "home"},
		{name: "none", registry: twoNoDefault, wantErr: ErrNoServer},
		{name: "empty registry", registry: &Registry{Version: 1}, wantErr: ErrNoServer},
		{name: "nil registry", registry: nil, wantErr: ErrNoServer},
		{name: "unknown flag", registry: two, flag: "nope", wantErr: ErrServerNotFound},
		{name: "unknown project server", registry: two, projectServer: "ghost", wantErr: ErrServerNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveServerName(tt.registry, tt.flag, tt.projectServer)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("error = %v, want %v", err, tt.wantErr)
				}
				if tt.wantErr == ErrNoServer && err.Error() != "no server specified; run `coon server add` or `coon server use`" {
					t.Errorf("message = %q, want the spec-locked text", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if got != tt.want {
				t.Errorf("ResolveServerName() = %q, want %q", got, tt.want)
			}
		})
	}
}
