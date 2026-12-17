package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coon/cli/internal/version"
)

func TestVersionCommand(t *testing.T) {
	prevVersion, prevCommit, prevDate := version.Version, version.Commit, version.BuildDate
	version.Version, version.Commit, version.BuildDate = "1.2.3", "abc1234", "2026-01-15"
	t.Cleanup(func() { version.Version, version.Commit, version.BuildDate = prevVersion, prevCommit, prevDate })

	stdout, stderr, code := run(t, "version")
	if code != ExitOK {
		t.Fatalf("version exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"coon version 1.2.3", "commit: abc1234", "built: 2026-01-15", "go: go"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q missing %q", stdout, want)
		}
	}
}

func TestVersionCommandUnknownBuildMetadata(t *testing.T) {
	prevVersion, prevCommit, prevDate := version.Version, version.Commit, version.BuildDate
	version.Version, version.Commit, version.BuildDate = "dev", "", ""
	t.Cleanup(func() { version.Version, version.Commit, version.BuildDate = prevVersion, prevCommit, prevDate })

	stdout, _, code := run(t, "version")
	if code != ExitOK {
		t.Fatalf("version exit = %d", code)
	}
	if !strings.Contains(stdout, "commit: unknown") || !strings.Contains(stdout, "built: unknown") {
		t.Errorf("stdout %q missing unknown markers", stdout)
	}
}

func TestCommandTreeIncludesDistributionCommands(t *testing.T) {
	root := NewRootCmd()
	for _, name := range []string{"version", "update"} {
		if cmd, _, err := root.Find([]string{name}); err != nil || cmd.Name() != name {
			t.Errorf("command %q not registered (err=%v)", name, err)
		}
	}
	updateCmd, _, _ := root.Find([]string{"update"})
	for _, flag := range []string{"check", "force", "yes"} {
		if updateCmd.Flags().Lookup(flag) == nil {
			t.Errorf("update --%s not registered", flag)
		}
	}
}

func TestVersionCommandDoesNotTouchConfig(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	// A hostile real cwd/config must not matter to `coon version`.
	if _, _, code := run(t, "version"); code != ExitOK {
		t.Fatalf("version exit = %d", code)
	}
}

// Guard: fails loudly if testdata is moved without updating update_cmd_test.
func TestUpdateFixturePathExists(t *testing.T) {
	path := filepath.Join(updateTestdataDir, "artifact.txt")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("missing update fixture %s: %v", path, err)
	}
}
