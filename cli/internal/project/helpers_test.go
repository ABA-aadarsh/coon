package project

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFile writes content to path, creating parent directories.
func writeFile(t *testing.T, path, content string) error {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// requireNoAncestorProject skips a test whose temp tree happens to sit inside a
// real coon project on this machine, which would break discovery assertions.
func requireNoAncestorProject(t *testing.T, dir string) {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("Abs(%s): %v", dir, err)
	}
	for d := abs; ; {
		if _, err := os.Stat(filepath.Join(d, FileName)); err == nil {
			t.Skipf("%s is inside a coon project (%s); skipping", abs, d)
		}
		parent := filepath.Dir(d)
		if parent == d {
			return
		}
		d = parent
	}
}

// mustWriteManifest writes a valid project manifest at dir/.coon.
func mustWriteManifest(t *testing.T, dir string) {
	t.Helper()
	if err := writeFile(t, filepath.Join(dir, FileName), validManifest()); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}
