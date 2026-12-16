package errlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// isolate points os.UserConfigDir at a fresh temp directory so tests never
// touch the real error log.
func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

func sample(offsetSeconds int) Entry {
	return Entry{
		Ts:      time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC).Add(time.Duration(offsetSeconds) * time.Second).Format(time.RFC3339),
		Version: "test",
		Cmd:     "push",
		Server:  "work",
		Code:    4,
		Class:   "api:CONFLICT",
		Err:     "revision diverged for app api",
	}
}

func TestAppendLoadRoundTrip(t *testing.T) {
	isolate(t)

	want := []Entry{sample(0), sample(1), sample(2)}
	for _, e := range want {
		if err := Append(e); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLoadMissingFile(t *testing.T) {
	isolate(t)

	entries, err := Load()
	if err != nil || entries != nil {
		t.Fatalf("load on missing file = (%v, %v), want (nil, nil)", entries, err)
	}
}

func TestLoadSkipsCorruptLines(t *testing.T) {
	isolate(t)

	if err := Append(sample(0)); err != nil {
		t.Fatalf("append: %v", err)
	}
	raw, err := os.ReadFile(Path())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// Simulate a crash mid-line, then a clean append after it.
	if err := os.WriteFile(Path(), append(raw, []byte("{trunc\n")...), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := Append(sample(1)); err != nil {
		t.Fatalf("append: %v", err)
	}
	entries, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("len = %d, want 2 (corrupt line skipped, not fatal)", len(entries))
	}
}

func TestAppendClipsLongMessages(t *testing.T) {
	isolate(t)

	e := sample(0)
	e.Err = strings.Repeat("x", maxErrRunes+100)
	if err := Append(e); err != nil {
		t.Fatalf("append: %v", err)
	}
	entries, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len = %d, want 1", len(entries))
	}
	if !strings.HasSuffix(entries[0].Err, "...") || len(entries[0].Err) != maxErrRunes+3 {
		t.Errorf("err not clipped: len %d", len(entries[0].Err))
	}
}

func TestRotationKeepsNewestHalf(t *testing.T) {
	isolate(t)

	// Each entry is ~200 bytes; append a few bytes past the cap so rotation
	// (checked before each append) fires.
	probe, err := json.Marshal(sample(0))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	lineLen := len(probe) + 1
	n := int(maxLogBytes)/lineLen + 3
	for i := 0; i < n; i++ {
		if err := Append(sample(i)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	raw, err := os.ReadFile(Path())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if int64(len(raw)) > maxLogBytes+int64(lineLen) {
		t.Errorf("file grew to %d bytes, want <= cap + one line", len(raw))
	}
	entries, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("rotation emptied the log")
	}
	// The kept tail must be the newest entries: the last append survives.
	if entries[len(entries)-1].Ts != sample(n-1).Ts {
		t.Errorf("newest entry lost after rotation: ts %s, want %s", entries[len(entries)-1].Ts, sample(n-1).Ts)
	}
}

func TestClear(t *testing.T) {
	isolate(t)

	if err := Append(sample(0)); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := Clear(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	entries, err := Load()
	if err != nil || len(entries) != 0 {
		t.Fatalf("after clear = (%v, %v), want empty", entries, err)
	}
	if err := Clear(); err != nil {
		t.Errorf("second clear must be idempotent, got %v", err)
	}
}

func TestPathUnderConfigDir(t *testing.T) {
	isolate(t)

	if got := Path(); filepath.Base(got) != "errors.jsonl" {
		t.Errorf("Path() = %q, want a basename of errors.jsonl", got)
	}
}
