// Package errlog persists local command failures so `coon errors` can turn
// them into frequency data (plans/07-cli-overview.md).
//
// The log lives at os.UserConfigDir()/coon/errors.jsonl: one JSON object per
// line, mode 0600. An entry never contains command arguments, secret values,
// or tokens — only the command path and derived classification. Writes are
// best-effort: a diagnostic feature must not change the outcome of the
// command it records, so callers drop every error this package returns.
package errlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/coon/cli/internal/config"
)

const (
	// maxLogBytes caps the file size; past it the newest half of the lines
	// is kept. One entry is a few hundred bytes, so overshoot per append is
	// bounded by a single line.
	maxLogBytes int64 = 1 << 20
	// maxErrRunes clips the recorded message so one wall of wrapped error
	// text cannot dominate the file.
	maxErrRunes = 500

	dirMode  fs.FileMode = 0o700
	fileMode fs.FileMode = 0o600
)

// Entry is one logged failure.
type Entry struct {
	// Ts is the UTC write time in RFC3339 form.
	Ts string `json:"ts"`
	// Version is the CLI version that produced the failure.
	Version string `json:"version"`
	// Cmd is the command path without the binary name, e.g. "push".
	Cmd string `json:"cmd"`
	// Server is the registry server name the command targeted, when known.
	// The URL is never recorded.
	Server string `json:"server,omitempty"`
	// Code is the process exit code (the stable contract in plans/07).
	Code int `json:"code"`
	// Class is the failure family: an api:<SERVER_CODE> tag or one of
	// auth/forbidden/conflict/network/config.
	Class string `json:"class"`
	// Err is the user-facing message, clipped to maxErrRunes.
	Err string `json:"err"`
}

// Path returns the log file path.
func Path() string { return config.ErrorLogPath() }

// Append records one entry: rotate the file if it grew past the cap, then
// append a single line. The entry's Err is clipped before writing.
func Append(e Entry) error {
	e.Err = clip(e.Err, maxErrRunes)
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode error log entry: %w", err)
	}
	line = append(line, '\n')

	path := Path()
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("create config dir %s: %w", filepath.Dir(path), err)
	}
	if err := rotateIfNeeded(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

// Load reads every entry. A missing file yields no entries and no error.
// Lines that fail to decode are skipped: a half-written line from a crashed
// process must not make the whole log unreadable.
func Load() ([]Entry, error) {
	raw, err := os.ReadFile(Path())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", Path(), err)
	}
	var entries []Entry
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// Clear deletes the log. A missing file is not an error, so clear is
// idempotent.
func Clear() error {
	if err := os.Remove(Path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", Path(), err)
	}
	return nil
}

// rotateIfNeeded rewrites the file keeping only its newest half of lines once
// it exceeds maxLogBytes. The size check is a stat so the common (under-cap)
// append never reads the file back. The rewrite goes through a same-directory
// temp file and a rename, so a crash never leaves a truncated log. Concurrent
// CLI runs can still race the rename (last writer wins); acceptable because
// the log is a best-effort diagnostic, not the system of record.
func rotateIfNeeded(path string) error {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() <= maxLogBytes {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("stat %s for rotation: %w", path, err)
		}
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s for rotation: %w", path, err)
	}
	if int64(len(raw)) <= maxLogBytes {
		return nil
	}
	cut := len(raw) / 2
	if idx := bytes.IndexByte(raw[cut:], '\n'); idx >= 0 {
		cut += idx + 1
	} else {
		cut = 0 // no newline in the newest half: nothing safely keepable
	}
	return writeAtomic(path, raw[cut:])
}

// writeAtomic writes data to path via a temp file in the same directory and a
// rename, with mode 0600 on unix.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".coon-errlog-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Chmod(fileMode); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmp, path, err)
	}
	return nil
}

// clip truncates s to at most max runes, marking the cut with "..." so a
// clipped message is never mistaken for a complete one.
func clip(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}
