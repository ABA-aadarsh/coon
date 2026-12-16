package project

import (
	"fmt"
	"os"
	"strings"
)

// AddApp declares one server-side app in the .coon at path and rewrites the
// manifest in the canonical committed form.
//
// Added reports whether the file changed. Declaring an app that is already
// present with the same id is a no-op (idempotent), while reusing a name or an
// id that belongs to something else is an error — .coon must never contain two
// entries for one app.
func AddApp(path string, app App) (*Config, bool, error) {
	cfg, err := Load(path)
	if err != nil {
		return nil, false, err
	}
	if err := ValidateAppName(app.Name); err != nil {
		return nil, false, err
	}
	if err := ValidateUUID(app.ID); err != nil {
		return nil, false, fmt.Errorf("app id: %w", err)
	}

	if existing, ok := cfg.App(app.Name); ok {
		if strings.EqualFold(existing.ID, app.ID) {
			return cfg, false, nil
		}
		return nil, false, fmt.Errorf(
			"app %q is already declared in %s with id %s; remove that entry first",
			app.Name, path, existing.ID)
	}
	for _, declared := range cfg.Apps {
		if strings.EqualFold(declared.ID, app.ID) {
			return nil, false, fmt.Errorf(
				"id %s is already declared as app %q in %s", app.ID, declared.Name, path)
		}
	}

	cfg.Apps = append(cfg.Apps, app)
	data, err := encodeManifest(cfg)
	if err != nil {
		return nil, false, err
	}
	// The written bytes must pass the same validation every reader applies, so a
	// hand-broken .coon cannot be silently "repaired" into a different shape.
	if _, err := Parse(data, path); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return nil, false, fmt.Errorf("write %s: %w", path, err)
	}
	return cfg, true, nil
}
