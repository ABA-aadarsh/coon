package update

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReplaceExecutable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "coon")
	if err := os.WriteFile(target, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+".old", []byte("stale backup"), 0o644); err != nil {
		t.Fatal(err)
	}

	newData := []byte("new binary contents")
	if err := ReplaceExecutable(target, newData); err != nil {
		t.Fatalf("ReplaceExecutable: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(newData) {
		t.Errorf("target content = %q, want %q", got, newData)
	}
	if _, err := os.Stat(target + ".old"); !os.IsNotExist(err) {
		t.Errorf("backup still exists after successful replace (err=%v)", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 && runtime.GOOS != "windows" {
		t.Errorf("replaced binary is not executable: mode %v", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".coon-update-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestReplaceExecutableMissingTarget(t *testing.T) {
	if err := ReplaceExecutable(filepath.Join(t.TempDir(), "absent"), []byte("x")); err == nil {
		t.Error("ReplaceExecutable unexpectedly succeeded for missing target")
	}
}
