// Package project owns the project files described in plans/08-cli-config.md:
// the .coon manifest, the per-app .coon.<app> files, discovery, validation and
// the offline init scaffolding flows.
//
// All parsing is strict: unknown fields are rejected and every rule produces a
// typed error, so callers can map failures to exit codes without matching on
// strings.
package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/coon/cli/internal/config"
)

const (
	// FileName is the project manifest name, at the project root.
	FileName = ".coon"
	// AppFilePrefix prefixes per-app manifests: .coon.<app>.
	AppFilePrefix = ".coon."
	// ConflictSuffix marks push-conflict files; never an app manifest.
	ConflictSuffix = ".conflict-resolve"
	// SchemaVersion is the only manifest version this CLI accepts.
	SchemaVersion = 1
	// FileTypeEnv and FileTypeDevVars are the only supported file styles.
	FileTypeEnv     = ".env"
	FileTypeDevVars = ".dev.vars"
	// DefaultEnvironmentName is the environment created by `coon init` when
	// none is supplied.
	DefaultEnvironmentName = "dev"
)

// Config is a parsed project manifest (.coon).
type Config struct {
	// Version must be 1.
	Version int `json:"version"`
	// Server is the registry server this project syncs with.
	Server string `json:"server"`
	// Project identifies the server-side project.
	Project Project `json:"project"`
	// Apps lists the project's apps; each must exist server-side at sync time.
	Apps []App `json:"apps"`
	// Environments lists the named environments; at least one is required.
	Environments []Environment `json:"environments"`
}

// Project identifies the server-side project a .coon points at.
type Project struct {
	// Name is the project name, matching ^[A-Za-z0-9][A-Za-z0-9_\-\.]{0,63}$.
	Name string `json:"name"`
	// ID is the server-side project UUID.
	ID string `json:"id"`
}

// App is one project app declaration.
type App struct {
	// Name matches ^[A-Za-z0-9][A-Za-z0-9_\-\.]{0,63}$ and is unique in the file.
	Name string `json:"name"`
	// ID is the server-side app UUID.
	ID string `json:"id"`
}

// Environment is a named environment and the file style it syncs to.
type Environment struct {
	// Name matches ^[a-z0-9][a-z0-9_-]{0,31}$ and is unique in the file.
	Name string `json:"name"`
	// FileType is ".env" or ".dev.vars".
	FileType string `json:"fileType"`
}

// App returns the declared app with the given name.
func (c *Config) App(name string) (App, bool) {
	if c == nil {
		return App{}, false
	}
	for _, a := range c.Apps {
		if a.Name == name {
			return a, true
		}
	}
	return App{}, false
}

// Environment returns the declared environment with the given name.
func (c *Config) Environment(name string) (Environment, bool) {
	if c == nil {
		return Environment{}, false
	}
	for _, e := range c.Environments {
		if e.Name == name {
			return e, true
		}
	}
	return Environment{}, false
}

// Parse decodes and validates a .coon document. path is the file path used in
// error messages; pass "" for in-memory documents (errors then carry no path).
func Parse(raw []byte, path string) (*Config, error) {
	var c Config
	if err := decodeStrict(raw, &c); err != nil {
		return nil, decodeError(path, raw, err)
	}
	if err := c.validate(path, newLayout(raw)); err != nil {
		return nil, err
	}
	return &c, nil
}

// Load reads, decodes and validates the .coon file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(raw, path)
}

// validate enforces every .coon rule from plans/08-cli-config.md.
func (c *Config) validate(path string, l *layout) error {
	if c.Version != SchemaVersion {
		return fieldError(path, l.topLine("version"),
			fmt.Sprintf("version: must be %d, got %d", SchemaVersion, c.Version))
	}
	if c.Server == "" {
		return fieldError(path, l.topLine("server"),
			"server: required (it names a registry server; see `coon server add`)")
	}
	if err := config.ValidateName(c.Server); err != nil {
		return fieldError(path, l.topLine("server"), "server: "+err.Error())
	}

	if c.Project.Name == "" {
		return fieldError(path, l.topLine("project"), "project.name: required")
	}
	if !appNamePattern.MatchString(c.Project.Name) {
		return fieldError(path, l.topLine("project"),
			fmt.Sprintf("project.name: %q must match %s", c.Project.Name, appNamePattern))
	}
	if err := ValidateUUID(c.Project.ID); err != nil {
		return fieldError(path, l.topLine("project"), "project.id: "+err.Error())
	}

	seenApps := make(map[string]bool, len(c.Apps))
	for i, a := range c.Apps {
		line := l.elemLine("apps", i)
		if a.Name == "" {
			return fieldError(path, line, fmt.Sprintf("apps[%d].name: required", i))
		}
		if !appNamePattern.MatchString(a.Name) {
			return fieldError(path, line,
				fmt.Sprintf("apps[%d].name: %q must match %s", i, a.Name, appNamePattern))
		}
		if err := ValidateUUID(a.ID); err != nil {
			return fieldError(path, line, fmt.Sprintf("apps[%d].id: %v", i, err))
		}
		if seenApps[a.Name] {
			return fieldError(path, line,
				fmt.Sprintf("apps[%d].name: duplicate app name %q", i, a.Name))
		}
		seenApps[a.Name] = true
	}

	lineFor := func(i int) int {
		if i < 0 {
			return l.topLine("environments")
		}
		return l.elemLine("environments", i)
	}
	return validateEnvironments(path, c.Environments, lineFor)
}

// emptyEnvironmentsMsg is shared by file validation and --envs flag parsing.
const emptyEnvironmentsMsg = "environments: at least one environment is required (e.g. dev=.dev.vars)"

// validateEnvironments enforces the environment rules: name grammar, the two
// allowed file types, and uniqueness. lineFor(i) locates entry i; lineFor(-1)
// locates the environments list itself.
func validateEnvironments(path string, envs []Environment, lineFor func(i int) int) error {
	if len(envs) == 0 {
		return fieldError(path, lineFor(-1), emptyEnvironmentsMsg)
	}
	seen := make(map[string]bool, len(envs))
	for i, e := range envs {
		line := lineFor(i)
		if err := config.ValidateName(e.Name); err != nil {
			return fieldError(path, line, fmt.Sprintf("environments[%d].name: %v", i, err))
		}
		if !validFileType(e.FileType) {
			return fieldError(path, line, fmt.Sprintf(
				"environments[%d].fileType: must be %q or %q, got %q",
				i, FileTypeEnv, FileTypeDevVars, e.FileType))
		}
		if seen[e.Name] {
			return fieldError(path, line,
				fmt.Sprintf("environments[%d].name: duplicate environment name %q", i, e.Name))
		}
		seen[e.Name] = true
	}
	return nil
}

// validFileType reports whether ft is one of the two supported styles.
func validFileType(ft string) bool {
	return ft == FileTypeEnv || ft == FileTypeDevVars
}

// decodeStrict decodes exactly one JSON object and rejects unknown fields, so a
// typo such as "enviroments" fails instead of silently reading as empty.
func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected data after the top-level JSON object")
		}
		return err
	}
	return nil
}
