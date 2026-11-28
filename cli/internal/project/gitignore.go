package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// GitignoreBlock is the exact block appended by `coon init` and
// `coon app init` (plans/08-cli-config.md).
const GitignoreBlock = "# coon-generated env files\n" +
	".dev.vars\n" +
	".env\n" +
	"\n" +
	"# coon conflicts\n" +
	".coon.*.conflict-resolve\n"

// GitignoreEnsure appends the coon block to the .gitignore at path, creating
// the file when absent. Existing lines are never rewritten or deleted and a
// second call is a no-op. skip disables all work (--no-gitignore).
func GitignoreEnsure(path string, skip bool) error {
	if skip {
		return nil
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	content := string(existing)
	if hasGitignoreBlock(content) {
		return nil
	}

	var out strings.Builder
	if content != "" {
		out.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			out.WriteString("\n")
		}
		out.WriteString("\n")
	}
	out.WriteString(GitignoreBlock)

	if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// hasGitignoreBlock reports whether every block line already exists as its own
// line, treating CRLF and LF endings alike.
func hasGitignoreBlock(content string) bool {
	normalized := "\n" + strings.ReplaceAll(content, "\r\n", "\n") + "\n"
	for _, line := range strings.Split(strings.TrimSuffix(GitignoreBlock, "\n"), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(normalized, "\n"+line+"\n") {
			return false
		}
	}
	return true
}
