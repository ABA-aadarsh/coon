package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	addTestProjectID = "11111111-1111-4111-8111-111111111111"
	addTestAppID     = "22222222-2222-4222-8222-222222222222"
	addTestOtherID   = "33333333-3333-4333-8333-333333333333"
)

// writeAddManifest writes a .coon with no apps, so AddApp has something to add.
func writeAddManifest(t *testing.T, dir string, apps []App) string {
	t.Helper()
	cfg := &Config{
		Version:      SchemaVersion,
		Server:       "home",
		Project:      Project{Name: "acme", ID: addTestProjectID},
		Apps:         apps,
		Environments: []Environment{{Name: "dev", FileType: FileTypeDevVars}},
	}
	data, err := encodeManifest(cfg)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return path
}

func TestAddAppAppends(t *testing.T) {
	path := writeAddManifest(t, t.TempDir(), nil)

	cfg, added, err := AddApp(path, App{Name: "api", ID: addTestAppID})
	if err != nil {
		t.Fatalf("AddApp: %v", err)
	}
	if !added {
		t.Error("added = false, want true for a new app")
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0] != (App{Name: "api", ID: addTestAppID}) {
		t.Errorf("apps = %+v", cfg.Apps)
	}

	// The written file is reloadable and keeps the canonical form.
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(reloaded.Apps) != 1 || reloaded.Apps[0].ID != addTestAppID {
		t.Errorf("reloaded apps = %+v", reloaded.Apps)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") || !strings.Contains(string(raw), "\n  \"apps\"") {
		t.Errorf("manifest lost its committed form:\n%s", raw)
	}
}

func TestAddAppIdempotent(t *testing.T) {
	path := writeAddManifest(t, t.TempDir(), []App{{Name: "api", ID: addTestAppID}})

	_, added, err := AddApp(path, App{Name: "api", ID: addTestAppID})
	if err != nil {
		t.Fatalf("AddApp: %v", err)
	}
	if added {
		t.Error("added = true, want a no-op for an already declared app")
	}
}

func TestAddAppRejectsNameReuseWithDifferentID(t *testing.T) {
	path := writeAddManifest(t, t.TempDir(), []App{{Name: "api", ID: addTestAppID}})

	_, _, err := AddApp(path, App{Name: "api", ID: addTestOtherID})
	if err == nil {
		t.Fatal("want an error for a reused app name with a different id")
	}
	if !strings.Contains(err.Error(), "already declared") {
		t.Errorf("error = %v, want the already-declared hint", err)
	}
}

func TestAddAppRejectsIDReuse(t *testing.T) {
	path := writeAddManifest(t, t.TempDir(), []App{{Name: "api", ID: addTestAppID}})

	_, _, err := AddApp(path, App{Name: "web", ID: addTestAppID})
	if err == nil {
		t.Fatal("want an error for an id already used by another app")
	}
	if !strings.Contains(err.Error(), "already declared as app") {
		t.Errorf("error = %v", err)
	}
}

func TestAddAppValidatesInput(t *testing.T) {
	path := writeAddManifest(t, t.TempDir(), nil)

	if _, _, err := AddApp(path, App{Name: "not an app", ID: addTestAppID}); err == nil {
		t.Error("want an error for an invalid app name")
	}
	if _, _, err := AddApp(path, App{Name: "api", ID: "not-a-uuid"}); err == nil {
		t.Error("want an error for an invalid app id")
	}

	// Neither failure writes anything.
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Apps) != 0 {
		t.Errorf("apps = %+v, want the manifest untouched", cfg.Apps)
	}
}

func TestAddAppRejectsBrokenManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	broken := []byte("{not json")
	if err := os.WriteFile(path, broken, 0o644); err != nil {
		t.Fatalf("write broken manifest: %v", err)
	}

	if _, _, err := AddApp(path, App{Name: "api", ID: addTestAppID}); err == nil {
		t.Fatal("want an error for a malformed .coon")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if string(raw) != string(broken) {
		t.Error("AddApp rewrote a broken manifest instead of refusing")
	}
}
