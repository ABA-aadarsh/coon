package project

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInitNonInteractive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	requireNoAncestorProject(t, dir)

	res, err := Init(InitOptions{Dir: dir, Server: "home", ProjectName: "acme"})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !res.ProjectIDGenerated {
		t.Error("ProjectIDGenerated = false, want true")
	}
	if want := filepath.Join(dir, FileName); res.ConfigPath != want {
		t.Errorf("ConfigPath = %q, want %q", res.ConfigPath, want)
	}

	cfg, err := Load(res.ConfigPath)
	if err != nil {
		t.Fatalf("Load written .coon: %v", err)
	}
	if cfg.Version != 1 || cfg.Server != "home" || cfg.Project.Name != "acme" {
		t.Errorf("manifest = %+v", cfg)
	}
	if err := ValidateUUID(cfg.Project.ID); err != nil {
		t.Errorf("project id: %v", err)
	}
	if len(cfg.Apps) != 0 {
		t.Errorf("Apps = %+v, want empty", cfg.Apps)
	}
	if len(cfg.Environments) != 1 || cfg.Environments[0] != (Environment{Name: "dev", FileType: FileTypeDevVars}) {
		t.Errorf("Environments = %+v, want the dev default", cfg.Environments)
	}

	raw := readFile(t, res.ConfigPath)
	if !strings.HasSuffix(raw, "}\n") {
		t.Errorf("manifest does not end with a newline: %q", raw)
	}
	ign := readFile(t, filepath.Join(dir, ".gitignore"))
	if !strings.Contains(ign, "# coon-generated env files") {
		t.Errorf(".gitignore missing the block: %q", ign)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(res.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf(".coon mode = %o, want 644", got)
		}
	}
}

func TestInitExplicitOptions(t *testing.T) {
	dir := t.TempDir()
	requireNoAncestorProject(t, dir)

	envs := []Environment{{Name: "dev", FileType: FileTypeDevVars}, {Name: "prod", FileType: FileTypeEnv}}
	res, err := Init(InitOptions{
		Dir:           dir,
		Server:        "work",
		ProjectName:   "acme",
		ProjectID:     testProjectID,
		Environments:  envs,
		SkipGitignore: true,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.ProjectIDGenerated {
		t.Error("ProjectIDGenerated = true, want false for an explicit id")
	}
	cfg, err := Load(res.ConfigPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Project.ID != testProjectID {
		t.Errorf("Project.ID = %q, want %q", cfg.Project.ID, testProjectID)
	}
	if len(cfg.Environments) != 2 || cfg.Environments[1].Name != "prod" {
		t.Errorf("Environments = %+v", cfg.Environments)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(err) {
		t.Errorf("--no-gitignore still wrote .gitignore (err = %v)", err)
	}
}

func TestInitRefusesInsideProject(t *testing.T) {
	root := t.TempDir()
	requireNoAncestorProject(t, root)
	mustWriteManifest(t, root)
	dir := filepath.Join(root, "sub")

	_, err := Init(InitOptions{Dir: dir, Server: "home", ProjectName: "acme"})
	if !errors.Is(err, ErrAlreadyInProject) {
		t.Fatalf("Init inside a project = %v, want ErrAlreadyInProject", err)
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Errorf("message = %q, want it to mention --force", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(statErr) {
		t.Errorf("refused init still wrote .coon")
	}

	if _, err := Init(InitOptions{Dir: dir, Server: "home", ProjectName: "acme", Force: true}); err != nil {
		t.Fatalf("Init with Force: %v", err)
	}
	cfg, err := Load(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("Load nested .coon: %v", err)
	}
	if cfg.Project.Name != "acme" {
		t.Errorf("Project.Name = %q, want acme", cfg.Project.Name)
	}
}

func TestInitErrors(t *testing.T) {
	tests := []struct {
		name    string
		opts    InitOptions
		wantErr string
	}{
		{
			name:    "missing server",
			opts:    InitOptions{Server: "", ProjectName: "acme"},
			wantErr: "server: invalid name",
		},
		{
			name:    "bad server",
			opts:    InitOptions{Server: "Home", ProjectName: "acme"},
			wantErr: "server: invalid name",
		},
		{
			name:    "missing project name",
			opts:    InitOptions{Server: "home"},
			wantErr: "project name is required",
		},
		{
			name:    "bad project id",
			opts:    InitOptions{Server: "home", ProjectName: "acme", ProjectID: "abc"},
			wantErr: "project.id",
		},
		{
			name: "bad environment file type",
			opts: InitOptions{
				Server:       "home",
				ProjectName:  "acme",
				Environments: []Environment{{Name: "dev", FileType: ".env.local"}},
			},
			wantErr: "fileType: must be",
		},
		{
			name: "duplicate environments",
			opts: InitOptions{
				Server:      "home",
				ProjectName: "acme",
				Environments: []Environment{
					{Name: "dev", FileType: FileTypeDevVars},
					{Name: "dev", FileType: FileTypeEnv},
				},
			},
			wantErr: "duplicate environment name",
		},
		{
			name:    "interactive without a reader",
			opts:    InitOptions{Server: "home", Interactive: true},
			wantErr: "needs an input reader",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			requireNoAncestorProject(t, dir)
			tt.opts.Dir = dir

			res, err := Init(tt.opts)
			if err == nil {
				t.Fatalf("Init() = %+v, want error", res)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			if _, statErr := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(statErr) {
				t.Errorf("failed init still wrote .coon")
			}
		})
	}
}

func TestInitInteractive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		opts     InitOptions
		wantName string
		wantEnvs []Environment
		wantOut  []string
	}{
		{
			name:     "both prompts, default envs",
			input:    "acme\n\n",
			wantName: "acme",
			wantEnvs: []Environment{{Name: "dev", FileType: FileTypeDevVars}},
			wantOut:  []string{"Project name: ", "Environments"},
		},
		{
			name:     "env list from prompt",
			input:    "acme\ndev=.dev.vars,prod=.env\n",
			wantName: "acme",
			wantEnvs: []Environment{{Name: "dev", FileType: FileTypeDevVars}, {Name: "prod", FileType: FileTypeEnv}},
			wantOut:  []string{"Project name: "},
		},
		{
			name:     "name given, env prompted",
			input:    "staging=.env\n",
			opts:     InitOptions{ProjectName: "given"},
			wantName: "given",
			wantEnvs: []Environment{{Name: "staging", FileType: FileTypeEnv}},
			wantOut:  []string{"Environments"},
		},
		{
			name:    "no name typed",
			input:   "\n\n",
			wantOut: []string{"Project name: "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			requireNoAncestorProject(t, dir)
			var out bytes.Buffer
			opts := tt.opts
			opts.Dir = dir
			opts.Server = "home"
			opts.Interactive = true
			opts.In = strings.NewReader(tt.input)
			opts.Out = &out

			res, err := Init(opts)
			if tt.wantName == "" {
				if err == nil || !strings.Contains(err.Error(), "project name is required") {
					t.Fatalf("Init() error = %v, want project name required", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			if res.Config.Project.Name != tt.wantName {
				t.Errorf("Project.Name = %q, want %q", res.Config.Project.Name, tt.wantName)
			}
			if len(res.Config.Environments) != len(tt.wantEnvs) {
				t.Fatalf("Environments = %+v, want %+v", res.Config.Environments, tt.wantEnvs)
			}
			for i, want := range tt.wantEnvs {
				if res.Config.Environments[i] != want {
					t.Errorf("environment %d = %+v, want %+v", i, res.Config.Environments[i], want)
				}
			}
			for _, want := range tt.wantOut {
				if !strings.Contains(out.String(), want) {
					t.Errorf("prompt output = %q, want it to contain %q", out.String(), want)
				}
			}
		})
	}
}

func TestAppInit(t *testing.T) {
	dir := t.TempDir()
	proj := testProjectConfig()

	res, err := AppInit(AppInitOptions{Project: proj, AppName: "api", Dir: dir})
	if err != nil {
		t.Fatalf("AppInit: %v", err)
	}
	if want := filepath.Join(dir, ".coon.api"); res.ConfigPath != want {
		t.Errorf("ConfigPath = %q, want %q", res.ConfigPath, want)
	}

	app, err := LoadApp(res.ConfigPath)
	if err != nil {
		t.Fatalf("LoadApp: %v", err)
	}
	if app.Version != 1 || app.App.Name != "api" || app.App.ID != testAPIID {
		t.Errorf("app manifest = %+v", app)
	}
	if app.Environment != "dev" || app.FileType != FileTypeDevVars {
		t.Errorf("Environment/FileType = %q/%q, want dev/.dev.vars", app.Environment, app.FileType)
	}
	if err := ValidateAppFileAt(res.ConfigPath, app, proj); err != nil {
		t.Errorf("written app file does not validate: %v", err)
	}
	if ign := readFile(t, filepath.Join(dir, ".gitignore")); !strings.Contains(ign, "# coon-generated env files") {
		t.Errorf(".gitignore missing the block: %q", ign)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(res.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf(".coon.api mode = %o, want 644", got)
		}
	}
}

func TestAppInitEnvAndFileType(t *testing.T) {
	proj := testProjectConfig()

	t.Run("explicit environment", func(t *testing.T) {
		dir := t.TempDir()
		res, err := AppInit(AppInitOptions{Project: proj, AppName: "api", Env: "prod", Dir: dir})
		if err != nil {
			t.Fatalf("AppInit: %v", err)
		}
		if res.Config.Environment != "prod" || res.Config.FileType != FileTypeEnv {
			t.Errorf("Environment/FileType = %q/%q, want prod/.env", res.Config.Environment, res.Config.FileType)
		}
	})

	t.Run("matching file type", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := AppInit(AppInitOptions{Project: proj, AppName: "api", Env: "prod", FileType: FileTypeEnv, Dir: dir}); err != nil {
			t.Fatalf("AppInit: %v", err)
		}
	})

	t.Run("mismatched file type", func(t *testing.T) {
		dir := t.TempDir()
		_, err := AppInit(AppInitOptions{Project: proj, AppName: "api", Env: "prod", FileType: FileTypeDevVars, Dir: dir})
		if err == nil || !strings.Contains(err.Error(), `environment 'prod' in .coon is ".env"`) {
			t.Fatalf("error = %v, want both file types printed", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".coon.api")); !os.IsNotExist(statErr) {
			t.Error("failed app init still wrote the file")
		}
	})
}

func TestAppInitErrors(t *testing.T) {
	proj := testProjectConfig()
	tests := []struct {
		name    string
		opts    AppInitOptions
		wantErr string
	}{
		{name: "empty name", opts: AppInitOptions{}, wantErr: "app name is required"},
		{
			name:    "undeclared app",
			opts:    AppInitOptions{AppName: "ghost"},
			wantErr: "app 'ghost' not declared in .coon apps",
		},
		{
			name:    "unknown environment",
			opts:    AppInitOptions{AppName: "api", Env: "staging"},
			wantErr: "environment 'staging' not declared in .coon",
		},
		{name: "nil project", opts: AppInitOptions{AppName: "api"}, wantErr: "nil project config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := tt.opts
			if tt.wantErr != "nil project config" {
				opts.Project = proj
			}
			opts.Dir = dir
			res, err := AppInit(opts)
			if err == nil {
				t.Fatalf("AppInit() = %+v, want error", res)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestAppInitNoEnvironments(t *testing.T) {
	// A manifest without environments can only exist in memory, but app init
	// must not panic or write a broken file.
	proj := testProjectConfig()
	proj.Environments = nil
	_, err := AppInit(AppInitOptions{Project: proj, AppName: "api", Dir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "at least one environment") {
		t.Fatalf("error = %v, want the missing-environments message", err)
	}
}

func TestAppInitNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".coon.api")
	if err := writeFile(t, path, validAppManifest()); err != nil {
		t.Fatal(err)
	}
	_, err := AppInit(AppInitOptions{Project: testProjectConfig(), AppName: "api", Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want an exists error", err)
	}
	if got := readFile(t, path); got != validAppManifest() {
		t.Errorf("existing file was modified: %q", got)
	}
}

func TestAppInitDefaultsToCwd(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	res, err := AppInit(AppInitOptions{Project: testProjectConfig(), AppName: "api", SkipGitignore: true})
	if err != nil {
		t.Fatalf("AppInit: %v", err)
	}
	if want := filepath.Join(dir, ".coon.api"); res.ConfigPath != want {
		t.Errorf("ConfigPath = %q, want %q", res.ConfigPath, want)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(err) {
		t.Errorf("--no-gitignore still wrote .gitignore (err = %v)", err)
	}
}
