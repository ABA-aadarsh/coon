package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// ReplaceExecutable atomically replaces the executable at target with newData.
//
// It writes the new bytes to a temp file in the same directory (so the final
// rename stays on one filesystem), moves the current binary to "<target>.old",
// moves the new file into place, and removes the backup. On Windows the old
// running image can stay locked after exit-to-new-binary; that backup cleanup
// failure is deliberate and harmless — the next update removes the stale file.
func ReplaceExecutable(target string, newData []byte) error {
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("stat current binary %s: %w", target, err)
	}
	if info.IsDir() {
		return fmt.Errorf("current binary %s is a directory", target)
	}
	mode := info.Mode().Perm()
	if mode&0o111 == 0 {
		mode |= 0o755
	}

	dir := filepath.Dir(target)
	oldPath := target + ".old"

	// A previous interrupted update may have left the backup behind. Remove it
	// first so the rename below has a free target name.
	if err := os.Remove(oldPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// Windows may still hold an old image from an earlier run; ignore it
		// here and let the rename report a real collision.
		if runtime.GOOS != "windows" {
			return fmt.Errorf("remove stale backup %s: %w", oldPath, err)
		}
	}

	tmp, err := os.CreateTemp(dir, ".coon-update-*")
	if err != nil {
		return fmt.Errorf("create temp update file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(newData); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp update file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp update file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp update file: %w", err)
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return fmt.Errorf("chmod temp update file: %w", err)
	}

	if err := renameWithRetry(target, oldPath); err != nil {
		return fmt.Errorf("move current binary aside: %w", err)
	}
	if err := renameWithRetry(tmpPath, target); err != nil {
		// Put the old binary back so a failed update leaves a working tool.
		if restoreErr := renameWithRetry(oldPath, target); restoreErr != nil {
			return fmt.Errorf("install new binary: %w (restore failed: %v; original kept at %s)", err, restoreErr, oldPath)
		}
		return fmt.Errorf("install new binary: %w", err)
	}
	cleanup = false
	// Best-effort: on Windows the running process can still hold the old image
	// for a moment after it was renamed.
	_ = os.Remove(oldPath)
	return nil
}

// renameWithRetry retries a rename briefly on Windows, where antivirus and
// image scanners can transiently hold a handle to a just-written executable.
func renameWithRetry(from, to string) error {
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = 5
	}
	var err error
	for i := 0; i < attempts; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		if i+1 < attempts {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return err
}
