package project

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testProjectID = "7f3e4b2a-1c8d-4e5f-9a0b-2c3d4e5f6a7b"
	testAPIID     = "c1a2b3c4-d5e6-4f70-8192-a3b4c5d6e7f8"
	testWebID     = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
)

// validManifest is the reference .coon used by the table below. Its line
// numbers are relied on by the line-precision cases.
func validManifest() string {
	return `{
  "version": 1,
  "server": "home",
  "project": { "name": "acme", "id": "` + testProjectID + `" },
  "apps": [
    { "name": "api", "id": "` + testAPIID + `" }
  ],
  "environments": [
    { "name": "dev", "fileType": ".dev.vars" },
    { "name": "prod", "fileType": ".env" }
  ]
}`
}

// requireValidationError asserts err is a *ValidationError and returns it.
func requireValidationError(t *testing.T, err error) *ValidationError {
	t.Helper()
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error = %T (%v), want *ValidationError", err, err)
	}
	if !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("errors.Is(err, ErrInvalidConfig) = false")
	}
	return verr
}

func TestParseManifest(t *testing.T) {
	cfg, err := Parse([]byte(validManifest()), ".coon")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if cfg.Version != 1 || cfg.Server != "home" {
		t.Errorf("Version/Server = %d/%q, want 1/home", cfg.Version, cfg.Server)
	}
	if cfg.Project.Name != "acme" || cfg.Project.ID != testProjectID {
		t.Errorf("Project = %+v", cfg.Project)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].Name != "api" {
		t.Errorf("Apps = %+v", cfg.Apps)
	}
	if len(cfg.Environments) != 2 || cfg.Environments[1].Name != "prod" {
		t.Errorf("Environments = %+v", cfg.Environments)
	}
	if app, ok := cfg.App("api"); !ok || app.ID != testAPIID {
		t.Errorf("App(api) = %+v, %v", app, ok)
	}
	if _, ok := cfg.App("nope"); ok {
		t.Errorf("App(nope) reported ok")
	}
	if env, ok := cfg.Environment("prod"); !ok || env.FileType != FileTypeEnv {
		t.Errorf("Environment(prod) = %+v, %v", env, ok)
	}
	if _, ok := cfg.Environment("staging"); ok {
		t.Errorf("Environment(staging) reported ok")
	}
}

func TestParseManifestErrors(t *testing.T) {
	dupApps := `{
  "version": 1,
  "server": "home",
  "project": { "name": "acme", "id": "` + testProjectID + `" },
  "apps": [
    { "name": "api", "id": "` + testAPIID + `" },
    { "name": "api", "id": "` + testWebID + `" }
  ],
  "environments": [
    { "name": "dev", "fileType": ".dev.vars" }
  ]
}`
	dupEnvs := `{
  "version": 1,
  "server": "home",
  "project": { "name": "acme", "id": "` + testProjectID + `" },
  "apps": [],
  "environments": [
    { "name": "dev", "fileType": ".dev.vars" },
    { "name": "dev", "fileType": ".env" }
  ]
}`

	tests := []struct {
		name     string
		raw      string
		wantMsg  string
		wantLine int
	}{
		{
			name:     "future version",
			raw:      strings.Replace(validManifest(), `"version": 1`, `"version": 2`, 1),
			wantMsg:  "version: must be 1, got 2",
			wantLine: 2,
		},
		{
			name:    "missing version",
			raw:     strings.Replace(validManifest(), `  "version": 1,`+"\n", "", 1),
			wantMsg: "version: must be 1, got 0",
		},
		{
			name:    "version wrong type",
			raw:     strings.Replace(validManifest(), `"version": 1`, `"version": "1"`, 1),
			wantMsg: "version",
		},
		{
			name:     "bad server name",
			raw:      strings.Replace(validManifest(), `"server": "home"`, `"server": "Home"`, 1),
			wantMsg:  "server: invalid name",
			wantLine: 3,
		},
		{
			name:     "missing server",
			raw:      strings.Replace(validManifest(), `"server": "home"`, `"server": ""`, 1),
			wantMsg:  "server: required",
			wantLine: 3,
		},
		{
			name:     "bad project id",
			raw:      strings.Replace(validManifest(), testProjectID, "not-a-uuid", 1),
			wantMsg:  "project.id",
			wantLine: 4,
		},
		{
			name:     "bad app id",
			raw:      strings.Replace(validManifest(), testAPIID, "c1a2", 1),
			wantMsg:  "apps[0].id",
			wantLine: 6,
		},
		{
			name:     "duplicate app names",
			raw:      dupApps,
			wantMsg:  `duplicate app name "api"`,
			wantLine: 7,
		},
		{
			name:     "bad environment name",
			raw:      strings.Replace(validManifest(), `"name": "dev"`, `"name": "Dev"`, 1),
			wantMsg:  "environments[0].name: invalid name",
			wantLine: 9,
		},
		{
			name:     "bad file type",
			raw:      strings.Replace(validManifest(), `".dev.vars"`, `".env.local"`, 1),
			wantMsg:  `environments[0].fileType: must be ".env" or ".dev.vars"`,
			wantLine: 9,
		},
		{
			name:     "duplicate environments",
			raw:      dupEnvs,
			wantMsg:  `duplicate environment name "dev"`,
			wantLine: 8,
		},
		{
			name: "no environments",
			raw: strings.Replace(validManifest(), `[
    { "name": "dev", "fileType": ".dev.vars" },
    { "name": "prod", "fileType": ".env" }
  ]`, `[]`, 1),
			wantMsg:  "at least one environment",
			wantLine: 8,
		},
		{
			name:    "unknown field",
			raw:     strings.Replace(validManifest(), `"environments":`, `"enviroments":`, 1),
			wantMsg: `unknown field "enviroments"`,
		},
		{
			name:    "empty document",
			raw:     "",
			wantMsg: "empty or truncated",
		},
		{
			name:    "truncated document",
			raw:     `{"version": 1,`,
			wantMsg: "empty or truncated",
		},
		{
			name:    "trailing data",
			raw:     validManifest() + "\n{}",
			wantMsg: "unexpected data",
		},
		{
			name:    "not an object",
			raw:     `[]`,
			wantMsg: "cannot unmarshal array",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tt.raw), ".coon")
			if err == nil {
				t.Fatalf("Parse() = %+v, want error", cfg)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("message = %q, want it to contain %q", err, tt.wantMsg)
			}
			verr := requireValidationError(t, err)
			if tt.wantLine != 0 && verr.Line != tt.wantLine {
				t.Errorf("Line = %d, want %d (msg: %s)", verr.Line, tt.wantLine, verr.Msg)
			}
			if verr.Path != ".coon" {
				t.Errorf("Path = %q, want .coon", verr.Path)
			}
		})
	}
}

func TestLoadManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	cfg, err := Load(path)
	if err == nil {
		t.Fatalf("Load(missing) = %+v, want error", cfg)
	}

	if err := writeFile(t, path, validManifest()); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Project.Name != "acme" {
		t.Errorf("Project.Name = %q, want acme", cfg.Project.Name)
	}
}

func TestValidateUUID(t *testing.T) {
	tests := []struct {
		in    string
		valid bool
	}{
		{in: testProjectID, valid: true},
		{in: strings.ToUpper(testProjectID), valid: true},
		{in: "", valid: false},
		{in: "not-a-uuid", valid: false},
		{in: "7f3e4b2a-1c8d-4e5f-9a0b-2c3d4e5f6a7", valid: false},
		{in: "7f3e4b2a1c8d4e5f9a0b2c3d4e5f6a7bxx", valid: false},
		{in: "7f3e4b2a_1c8d-4e5f-9a0b-2c3d4e5f6a7b", valid: false},
	}
	for _, tt := range tests {
		if err := ValidateUUID(tt.in); (err == nil) != tt.valid {
			t.Errorf("ValidateUUID(%q) error = %v, want valid=%v", tt.in, err, tt.valid)
		}
	}
}
