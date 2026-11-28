package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitignoreEnsureCreates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")

	if err := GitignoreEnsure(path, false); err != nil {
		t.Fatalf("GitignoreEnsure: %v", err)
	}
	content := readFile(t, path)
	if content != GitignoreBlock {
		t.Errorf("content = %q, want exactly the block %q", content, GitignoreBlock)
	}
	if !strings.HasPrefix(content, "# coon-generated env files\n.dev.vars\n.env\n") {
		t.Errorf("block header lines changed: %q", content)
	}
	if !strings.Contains(content, "\n# coon conflicts\n.coon.*.conflict-resolve\n") {
		t.Errorf("conflict comment missing: %q", content)
	}
}

func TestGitignoreEnsureIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")

	for i := 0; i < 3; i++ {
		if err := GitignoreEnsure(path, false); err != nil {
			t.Fatalf("GitignoreEnsure #%d: %v", i+1, err)
		}
	}
	content := readFile(t, path)
	if got := strings.Count(content, "# coon-generated env files"); got != 1 {
		t.Errorf("block appears %d times, want 1:\n%s", got, content)
	}
	if content != GitignoreBlock {
		t.Errorf("repeated calls changed the file:\n%q", content)
	}
}

func TestGitignoreEnsureAppends(t *testing.T) {
	tests := []struct {
		name     string
		existing string
	}{
		{name: "with trailing newline", existing: "node_modules\ncli/coon\n"},
		{name: "without trailing newline", existing: "node_modules"},
		{name: "json user content", existing: "*.log\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".gitignore")
			if err := os.WriteFile(path, []byte(tt.existing), 0o644); err != nil {
				t.Fatal(err)
			}

			if err := GitignoreEnsure(path, false); err != nil {
				t.Fatalf("GitignoreEnsure: %v", err)
			}
			content := readFile(t, path)
			if !strings.HasPrefix(content, tt.existing) {
				t.Errorf("user lines were rewritten:\n%s", content)
			}
			if !strings.HasSuffix(content, GitignoreBlock) {
				t.Errorf("block not appended at the end:\n%s", content)
			}

			// A second run must not append again.
			if err := GitignoreEnsure(path, false); err != nil {
				t.Fatalf("second GitignoreEnsure: %v", err)
			}
			if again := readFile(t, path); again != content {
				t.Errorf("second run changed the file:\n%q\nwant\n%q", again, content)
			}
		})
	}
}

func TestGitignoreEnsureExistingBlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	// The block is already present, in CRLF form, among user lines.
	existing := "*.log\r\n\r\n" + strings.ReplaceAll(GitignoreBlock, "\n", "\r\n")
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GitignoreEnsure(path, false); err != nil {
		t.Fatalf("GitignoreEnsure: %v", err)
	}
	if got := readFile(t, path); got != existing {
		t.Errorf("file rewritten despite the block being present:\n%q", got)
	}
}

func TestGitignoreEnsureSkip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	if err := GitignoreEnsure(path, true); err != nil {
		t.Fatalf("GitignoreEnsure(skip): %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("skip created the file, stat err = %v", err)
	}
}

// readFile returns the file content as a string.
func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return string(raw)
}
