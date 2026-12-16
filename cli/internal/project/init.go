package project

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/coon/cli/internal/config"
)

// ErrAlreadyInProject is returned by Init when the target directory is inside
// an existing coon project and Force was not set.
var ErrAlreadyInProject = errors.New("already inside a coon project")

// InitOptions are the resolved inputs for `coon init`. Everything is explicit
// (including the prompt streams) so commands and tests never need a real TTY.
type InitOptions struct {
	// Dir receives .coon; empty means the working directory.
	Dir string
	// Server is the already-resolved registry server name; required.
	Server string
	// ProjectName is required. In interactive mode it is prompted for when empty.
	ProjectName string
	// ProjectID is a UUID; generated locally when empty.
	ProjectID string
	// ResolveProject is called with the final name and environments when
	// ProjectID is empty. The command layer uses it to create or adopt the
	// server-side project (and its environments) and return its UUID. Nil keeps
	// init offline: a local UUID is generated instead.
	ResolveProject func(name string, envs []Environment) (string, error)
	// Environments defaults to DefaultEnvironments when empty. In interactive
	// mode an empty list is prompted for (blank answer = default).
	Environments []Environment
	// Interactive enables the project-name and environment prompts.
	Interactive bool
	// In and Out carry the prompts; In is required when Interactive.
	In  io.Reader
	Out io.Writer
	// Force writes .coon even when the target is inside an existing project.
	Force bool
	// SkipGitignore disables .gitignore management (--no-gitignore).
	SkipGitignore bool
}

// InitResult reports what `coon init` wrote.
type InitResult struct {
	// ConfigPath is the written .coon path.
	ConfigPath string
	// Config is the manifest that was written.
	Config *Config
	// ProjectIDGenerated is true when Init generated a fresh project id.
	ProjectIDGenerated bool
}

// Init scaffolds a .coon file. It is offline except for the registry: no
// server-side resources are created (plans/08-cli-config.md).
func Init(opts InitOptions) (*InitResult, error) {
	dir, err := filepath.Abs(dirOrCwd(opts.Dir))
	if err != nil {
		return nil, fmt.Errorf("resolve init dir %s: %w", opts.Dir, err)
	}
	if err := config.ValidateName(opts.Server); err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}

	name := strings.TrimSpace(opts.ProjectName)
	envs := opts.Environments
	if opts.Interactive {
		name, envs, err = promptInit(opts, name, envs)
		if err != nil {
			return nil, err
		}
	}
	if name == "" {
		return nil, errors.New("project name is required")
	}
	if len(envs) == 0 {
		envs = DefaultEnvironments()
	}
	if err := validateEnvironments("", envs, func(int) int { return 0 }); err != nil {
		return nil, err
	}

	// Refuse before touching the server: an existing project must not be
	// half-written, and nothing is created server-side for a doomed init.
	root, discoverErr := Discover(dir)
	if discoverErr == nil && !opts.Force {
		return nil, fmt.Errorf("%w at %s; pass --force to write .coon anyway", ErrAlreadyInProject, root)
	}
	if discoverErr != nil && !errors.Is(discoverErr, ErrNotInProject) {
		return nil, discoverErr
	}

	id := strings.TrimSpace(opts.ProjectID)
	generated := false
	if id == "" {
		if opts.ResolveProject != nil {
			id, err = opts.ResolveProject(name, envs)
			if err != nil {
				return nil, err
			}
		} else {
			id, err = NewUUID()
			if err != nil {
				return nil, err
			}
			generated = true
		}
	}

	cfg := &Config{
		Version:      SchemaVersion,
		Server:       opts.Server,
		Project:      Project{Name: name, ID: id},
		Apps:         []App{},
		Environments: envs,
	}
	data, err := encodeManifest(cfg)
	if err != nil {
		return nil, err
	}

	cfgPath := filepath.Join(dir, FileName)
	// The written file must pass the same validation every reader applies.
	if _, err := Parse(data, cfgPath); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", cfgPath, err)
	}
	if err := GitignoreEnsure(filepath.Join(dir, ".gitignore"), opts.SkipGitignore); err != nil {
		return nil, err
	}
	return &InitResult{ConfigPath: cfgPath, Config: cfg, ProjectIDGenerated: generated}, nil
}

// promptInit runs the interactive `coon init` prompts: project name (required)
// and the environment list. The server is the caller's resolved default and the
// project id is generated, so neither is asked for.
func promptInit(opts InitOptions, name string, envs []Environment) (string, []Environment, error) {
	if opts.In == nil {
		return "", nil, errors.New("init: interactive mode needs an input reader")
	}
	br := bufio.NewReader(opts.In)
	var err error
	if name == "" {
		name, err = promptLine(br, opts.Out, "Project name: ")
		if err != nil {
			return "", nil, err
		}
		name = strings.TrimSpace(name)
	}
	if len(envs) == 0 {
		label := fmt.Sprintf("Environments (name=fileType, comma separated; blank for %s=%s): ",
			DefaultEnvironmentName, FileTypeDevVars)
		answer, err := promptLine(br, opts.Out, label)
		if err != nil {
			return "", nil, err
		}
		envs, err = ParseEnvironments(answer)
		if err != nil {
			return "", nil, err
		}
	}
	return name, envs, nil
}

// AppInitOptions are the resolved inputs for `coon app init`.
type AppInitOptions struct {
	// Project is the parsed .coon of the nearest project root.
	Project *Config
	// AppName is required and must be declared in Project.Apps.
	AppName string
	// Env selects the environment; empty means the first in Project.Environments.
	Env string
	// FileType is optional; when set it must equal the environment's fileType.
	FileType string
	// Dir receives .coon.<app>; empty means the working directory.
	Dir string
	// SkipGitignore disables .gitignore management (--no-gitignore).
	SkipGitignore bool
}

// AppInitResult reports what `coon app init` wrote.
type AppInitResult struct {
	// ConfigPath is the written .coon.<app> path.
	ConfigPath string
	// Config is the manifest that was written.
	Config *AppConfig
}

// AppInit scaffolds a .coon.<app> file for an app declared in .coon. It never
// overwrites an existing file — the user may have committed edits there.
func AppInit(opts AppInitOptions) (*AppInitResult, error) {
	if opts.Project == nil {
		return nil, errors.New("app init: nil project config")
	}
	name := strings.TrimSpace(opts.AppName)
	if name == "" {
		return nil, errors.New("app init: app name is required")
	}
	app, declared := opts.Project.App(name)
	if !declared {
		return nil, fmt.Errorf("app '%s' not declared in .coon apps; add it to .coon first", name)
	}

	envName := strings.TrimSpace(opts.Env)
	if envName == "" {
		if len(opts.Project.Environments) == 0 {
			return nil, errors.New(emptyEnvironmentsMsg)
		}
		envName = opts.Project.Environments[0].Name
	}
	env, ok := opts.Project.Environment(envName)
	if !ok {
		return nil, fmt.Errorf("environment '%s' not declared in .coon", envName)
	}
	if opts.FileType != "" && opts.FileType != env.FileType {
		return nil, fmt.Errorf("fileType mismatch: environment '%s' in .coon is %q but --file-type is %q",
			env.Name, env.FileType, opts.FileType)
	}

	dir, err := filepath.Abs(dirOrCwd(opts.Dir))
	if err != nil {
		return nil, fmt.Errorf("resolve target dir %s: %w", opts.Dir, err)
	}
	cfg := &AppConfig{
		Version:     SchemaVersion,
		App:         app,
		Environment: env.Name,
		FileType:    env.FileType,
	}
	data, err := encodeManifest(cfg)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, AppFileName(name))
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("%s already exists; edit it instead of re-running `coon app init`", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if _, err := ParseApp(data, path); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", path, err)
	}
	if err := GitignoreEnsure(filepath.Join(dir, ".gitignore"), opts.SkipGitignore); err != nil {
		return nil, err
	}
	return &AppInitResult{ConfigPath: path, Config: cfg}, nil
}

// encodeManifest renders a manifest in the committed form: two-space indent and
// a trailing newline, so repeated inits produce identical bytes.
func encodeManifest(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	return append(data, '\n'), nil
}

// dirOrCwd returns dir, or the working directory when dir is empty.
func dirOrCwd(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

// promptLine writes label and reads one line, tolerating a final line without a
// newline. br is shared across prompts so buffered input is not lost.
func promptLine(br *bufio.Reader, w io.Writer, label string) (string, error) {
	if w != nil {
		fmt.Fprint(w, label)
	}
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read prompt input: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
