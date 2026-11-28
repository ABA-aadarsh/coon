package project

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// validAppManifest is the reference .coon.<app> used below.
func validAppManifest() string {
	return `{
  "version": 1,
  "app": { "name": "api", "id": "` + testAPIID + `" },
  "environment": "dev",
  "fileType": ".dev.vars"
}`
}

func TestParseAppConfig(t *testing.T) {
	cfg, err := ParseApp([]byte(validAppManifest()), ".coon.api")
	if err != nil {
		t.Fatalf("ParseApp() error = %v", err)
	}
	if cfg.Version != 1 || cfg.App.Name != "api" || cfg.App.ID != testAPIID {
		t.Errorf("AppConfig = %+v", cfg)
	}
	if cfg.Environment != "dev" || cfg.FileType != FileTypeDevVars {
		t.Errorf("Environment/FileType = %q/%q", cfg.Environment, cfg.FileType)
	}
}

func TestParseAppConfigErrors(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantMsg  string
		wantLine int
	}{
		{
			name:     "version",
			raw:      strings.Replace(validAppManifest(), `"version": 1`, `"version": 2`, 1),
			wantMsg:  "version: must be 1, got 2",
			wantLine: 2,
		},
		{
			name:     "bad app id",
			raw:      strings.Replace(validAppManifest(), testAPIID, "nope", 1),
			wantMsg:  "app.id",
			wantLine: 3,
		},
		{
			name:     "bad app name",
			raw:      strings.Replace(validAppManifest(), `"name": "api"`, `"name": "-api"`, 1),
			wantMsg:  "app.name",
			wantLine: 3,
		},
		{
			name:     "missing environment",
			raw:      strings.Replace(validAppManifest(), `"environment": "dev"`, `"environment": ""`, 1),
			wantMsg:  "environment: required",
			wantLine: 4,
		},
		{
			name:     "bad environment name",
			raw:      strings.Replace(validAppManifest(), `"environment": "dev"`, `"environment": "Dev"`, 1),
			wantMsg:  "environment: invalid name",
			wantLine: 4,
		},
		{
			name:     "bad file type",
			raw:      strings.Replace(validAppManifest(), `".dev.vars"`, `".txt"`, 1),
			wantMsg:  "fileType: must be",
			wantLine: 5,
		},
		{
			name:    "unknown field",
			raw:     strings.Replace(validAppManifest(), `"fileType":`, `"extra": 1, "fileType":`, 1),
			wantMsg: `unknown field "extra"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := ParseApp([]byte(tt.raw), ".coon.api")
			if err == nil {
				t.Fatalf("ParseApp() = %+v, want error", cfg)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("message = %q, want it to contain %q", err, tt.wantMsg)
			}
			verr := requireValidationError(t, err)
			if tt.wantLine != 0 && verr.Line != tt.wantLine {
				t.Errorf("Line = %d, want %d (msg: %s)", verr.Line, tt.wantLine, verr.Msg)
			}
		})
	}
}

func TestLoadApp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".coon.api")
	if _, err := LoadApp(path); err == nil {
		t.Fatal("LoadApp(missing) = nil error, want error")
	}
	if err := writeFile(t, path, validAppManifest()); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadApp(path)
	if err != nil {
		t.Fatalf("LoadApp: %v", err)
	}
	if cfg.App.Name != "api" {
		t.Errorf("App.Name = %q, want api", cfg.App.Name)
	}
}

// testProjectConfig is a valid .coon used by the cross-file validation tests.
func testProjectConfig() *Config {
	return &Config{
		Version: 1,
		Server:  "home",
		Project: Project{Name: "acme", ID: testProjectID},
		Apps:    []App{{Name: "api", ID: testAPIID}, {Name: "web", ID: testWebID}},
		Environments: []Environment{
			{Name: "dev", FileType: FileTypeDevVars},
			{Name: "prod", FileType: FileTypeEnv},
		},
	}
}

func TestValidateAppFile(t *testing.T) {
	proj := testProjectConfig()
	tests := []struct {
		name    string
		app     *AppConfig
		wantErr string
	}{
		{
			name: "valid dev",
			app:  &AppConfig{Version: 1, App: App{Name: "api", ID: testAPIID}, Environment: "dev", FileType: FileTypeDevVars},
		},
		{
			name: "valid prod",
			app:  &AppConfig{Version: 1, App: App{Name: "api", ID: testAPIID}, Environment: "prod", FileType: FileTypeEnv},
		},
		{
			name:    "undeclared app",
			app:     &AppConfig{Version: 1, App: App{Name: "ghost", ID: testAPIID}, Environment: "dev", FileType: FileTypeDevVars},
			wantErr: "app 'ghost' in .coon.ghost not declared in .coon",
		},
		{
			name:    "app id mismatch",
			app:     &AppConfig{Version: 1, App: App{Name: "api", ID: testWebID}, Environment: "dev", FileType: FileTypeDevVars},
			wantErr: "has id " + testWebID,
		},
		{
			name:    "unknown environment",
			app:     &AppConfig{Version: 1, App: App{Name: "api", ID: testAPIID}, Environment: "staging", FileType: FileTypeDevVars},
			wantErr: "environment 'staging'",
		},
		{
			name:    "file type mismatch",
			app:     &AppConfig{Version: 1, App: App{Name: "api", ID: testAPIID}, Environment: "prod", FileType: FileTypeDevVars},
			wantErr: `fileType mismatch in .coon.api: file declares ".dev.vars" but environment 'prod' in .coon is ".env"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateAppFile(tt.app, proj)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAppFileName(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		appName string
		wantErr string
	}{
		{name: "match", path: filepath.Join("sub", ".coon.api"), appName: "api"},
		{
			name:    "stem mismatch",
			path:    ".coon.other",
			appName: "api",
			wantErr: `file stem "other" does not match app name "api"`,
		},
		{name: "not an app file", path: ".coon", appName: "api", wantErr: "not a .coon.<app> file"},
		{name: "conflict file", path: ".coon.api.conflict-resolve", appName: "api", wantErr: "not a .coon.<app> file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := &AppConfig{Version: 1, App: App{Name: tt.appName, ID: testAPIID}}
			err := ValidateAppFileName(tt.path, app)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAppFileAt(t *testing.T) {
	proj := testProjectConfig()
	app := &AppConfig{Version: 1, App: App{Name: "api", ID: testAPIID}, Environment: "dev", FileType: FileTypeDevVars}

	if err := ValidateAppFileAt(".coon.api", app, proj); err != nil {
		t.Fatalf("valid case: %v", err)
	}
	err := ValidateAppFileAt(".coon.web", app, proj)
	if err == nil || !strings.Contains(err.Error(), "file stem") {
		t.Fatalf("stem error = %v, want a stem mismatch first", err)
	}
}

func TestAppNameFromPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{in: ".coon.api", want: "api", ok: true},
		{in: filepath.Join("a", "b", ".coon.web"), want: "web", ok: true},
		{in: ".coon", ok: false},
		{in: ".coon.", ok: false},
		{in: ".coon.api.conflict-resolve", ok: false},
		{in: ".env", ok: false},
		{in: "coon.api", ok: false},
	}
	for _, tt := range tests {
		got, ok := AppNameFromPath(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("AppNameFromPath(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestValidateAppFileNil(t *testing.T) {
	if err := ValidateAppFile(nil, testProjectConfig()); err == nil {
		t.Error("ValidateAppFile(nil, proj) = nil, want error")
	}
	if err := ValidateAppFile(&AppConfig{}, nil); err == nil {
		t.Error("ValidateAppFile(app, nil) = nil, want error")
	}
	var nilCfg *Config
	if _, ok := nilCfg.App("api"); ok {
		t.Error("App on nil Config reported ok")
	}
	if _, ok := nilCfg.Environment("dev"); ok {
		t.Error("Environment on nil Config reported ok")
	}
}

func TestParseEnvironments(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []Environment
		wantErr string
	}{
		{
			name: "blank gives default",
			in:   "  ",
			want: []Environment{{Name: "dev", FileType: FileTypeDevVars}},
		},
		{
			name: "pairs",
			in:   "dev=.dev.vars, prod=.env",
			want: []Environment{{Name: "dev", FileType: FileTypeDevVars}, {Name: "prod", FileType: FileTypeEnv}},
		},
		{name: "missing equals", in: "dev", wantErr: "want name=fileType"},
		{name: "bad file type", in: "dev=.txt", wantErr: `must be ".env" or ".dev.vars"`},
		{name: "bad name", in: "Dev=.env", wantErr: "invalid name"},
		{name: "duplicate", in: "dev=.env,dev=.env", wantErr: "duplicate environment name"},
		{name: "only commas", in: ",,", wantErr: "at least one environment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseEnvironments(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("entry %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestNewUUID(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		id, err := NewUUID()
		if err != nil {
			t.Fatalf("NewUUID: %v", err)
		}
		if err := ValidateUUID(id); err != nil {
			t.Fatalf("NewUUID produced %q: %v", id, err)
		}
		if id[14] != '4' {
			t.Errorf("uuid %q is not version 4", id)
		}
		if !strings.Contains("89ab", string(id[19])) {
			t.Errorf("uuid %q has a bad variant nibble", id)
		}
		if seen[id] {
			t.Fatalf("duplicate uuid %q", id)
		}
		seen[id] = true
	}
}

func TestErrNotInProjectText(t *testing.T) {
	if got := ErrNotInProject.Error(); got != "not in a coon project (no .coon found walking up)" {
		t.Errorf("ErrNotInProject = %q, want the spec-locked text", got)
	}
	if !errors.Is(ErrNotInProject, ErrNotInProject) {
		t.Error("sentinel is not itself")
	}
}
