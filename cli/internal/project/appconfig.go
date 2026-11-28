package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/coon/cli/internal/config"
)

// AppConfig is a parsed per-app manifest (.coon.<app>).
type AppConfig struct {
	// Version must be 1.
	Version int `json:"version"`
	// App identifies the app; name and id must match an app in the nearest .coon.
	App App `json:"app"`
	// Environment names the environment synced by the directory holding this file.
	Environment string `json:"environment"`
	// FileType must equal that environment's fileType in .coon.
	FileType string `json:"fileType"`
}

// ParseApp decodes and validates a .coon.<app> document. path is used in error
// messages; pass "" for in-memory documents.
func ParseApp(raw []byte, path string) (*AppConfig, error) {
	var a AppConfig
	if err := decodeStrict(raw, &a); err != nil {
		return nil, decodeError(path, raw, err)
	}
	if err := a.validate(path, newLayout(raw)); err != nil {
		return nil, err
	}
	return &a, nil
}

// LoadApp reads, decodes and validates the .coon.<app> file at path.
func LoadApp(path string) (*AppConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseApp(raw, path)
}

// validate enforces the .coon.<app> rules from plans/08-cli-config.md.
func (a *AppConfig) validate(path string, l *layout) error {
	if a.Version != SchemaVersion {
		return fieldError(path, l.topLine("version"),
			fmt.Sprintf("version: must be %d, got %d", SchemaVersion, a.Version))
	}
	if a.App.Name == "" {
		return fieldError(path, l.topLine("app"), "app.name: required")
	}
	if !appNamePattern.MatchString(a.App.Name) {
		return fieldError(path, l.topLine("app"),
			fmt.Sprintf("app.name: %q must match %s", a.App.Name, appNamePattern))
	}
	if err := ValidateUUID(a.App.ID); err != nil {
		return fieldError(path, l.topLine("app"), "app.id: "+err.Error())
	}
	if a.Environment == "" {
		return fieldError(path, l.topLine("environment"), "environment: required")
	}
	if err := config.ValidateName(a.Environment); err != nil {
		return fieldError(path, l.topLine("environment"), "environment: "+err.Error())
	}
	if !validFileType(a.FileType) {
		return fieldError(path, l.topLine("fileType"), fmt.Sprintf(
			"fileType: must be %q or %q, got %q", FileTypeEnv, FileTypeDevVars, a.FileType))
	}
	return nil
}

// AppNameFromPath extracts the app name from a .coon.<app> file path. It
// reports false for the project manifest, conflict files and any other name.
func AppNameFromPath(path string) (string, bool) {
	base := filepath.Base(path)
	name, ok := strings.CutPrefix(base, AppFilePrefix)
	if !ok || name == "" || strings.HasSuffix(name, ConflictSuffix) {
		return "", false
	}
	return name, true
}

// AppFileName returns the manifest name for an app: ".coon.<app>".
func AppFileName(app string) string { return AppFilePrefix + app }
