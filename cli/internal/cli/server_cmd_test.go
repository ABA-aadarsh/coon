package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/coon/cli/internal/config"
)

func TestServerAddListUseRemove(t *testing.T) {
	isolateConfig(t)
	noProject(t)

	stdout, stderr, code := run(t, "server", "add", "home", "https://coon.example.com/")
	if code != ExitOK {
		t.Fatalf("server add exit = %d, want 0 (stderr: %s)", code, stderr)
	}
	if want := "added server home (https://coon.example.com)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	stdout, _, code = run(t, "server", "list")
	if code != ExitOK {
		t.Fatalf("server list exit = %d, want 0", code)
	}
	for _, want := range []string{"home", "https://coon.example.com", "name", "url"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("server list output %q missing %q", stdout, want)
		}
	}

	stdout, _, code = run(t, "server", "use", "home")
	if code != ExitOK || stdout != "default server is now home\n" {
		t.Errorf("server use = %q (exit %d), want %q", stdout, code, "default server is now home\n")
	}

	stdout, _, code = run(t, "server", "list", "--json")
	if code != ExitOK {
		t.Fatalf("server list --json exit = %d, want 0", code)
	}
	var registry config.Registry
	if err := json.Unmarshal([]byte(stdout), &registry); err != nil {
		t.Fatalf("--json output is not JSON: %v (%q)", err, stdout)
	}
	if registry.DefaultServer != "home" || len(registry.Servers) != 1 || registry.Servers[0].Name != "home" {
		t.Errorf("--json registry = %+v", registry)
	}

	stdout, _, code = run(t, "server", "remove", "home")
	if code != ExitOK || stdout != "removed server home\n" {
		t.Errorf("server remove = %q (exit %d)", stdout, code)
	}
	reloaded, err := config.Load()
	if err != nil {
		t.Fatalf("Load after remove: %v", err)
	}
	if len(reloaded.Servers) != 0 || reloaded.DefaultServer != "" {
		t.Errorf("registry after remove = %+v, want empty", reloaded)
	}

	stdout, _, code = run(t, "server", "list")
	if code != ExitOK || !strings.Contains(stdout, "no servers registered") {
		t.Errorf("empty server list = %q (exit %d)", stdout, code)
	}
}

func TestServerRemoveDeletesSession(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "home", "https://coon.example.com")
	saveTestSession(t, "home", liveSession("tok", "a@b.com", "user"))

	if _, stderr, code := run(t, "server", "remove", "home"); code != ExitOK {
		t.Fatalf("server remove exit = %d (stderr: %s)", code, stderr)
	}
	if _, err := os.Stat(config.SessionPath("home")); !os.IsNotExist(err) {
		t.Errorf("stale session survived server remove (err = %v)", err)
	}
}

func TestServerCommandErrors(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "http non-local url", args: []string{"server", "add", "bad", "http://coon.example.com"}, wantErr: "http is only allowed for 127.0.0.1 or localhost"},
		{name: "bad name", args: []string{"server", "add", "Home", "https://coon.example.com"}, wantErr: "invalid name"},
		{name: "missing args", args: []string{"server", "add", "home"}, wantErr: "accepts 2 arg(s)"},
		{name: "use unknown", args: []string{"server", "use", "ghost"}, wantErr: "not found in the registry"},
		{name: "remove unknown", args: []string{"server", "remove", "ghost"}, wantErr: "not found in the registry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			noProject(t)
			registerServer(t, "home", "https://coon.example.com")

			_, stderr, code := run(t, tt.args...)
			if code != ExitFailure {
				t.Errorf("exit = %d, want %d (stderr: %s)", code, ExitFailure, stderr)
			}
			if !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantErr)
			}
		})
	}
}

func TestServerAddDuplicate(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	if _, stderr, code := run(t, "server", "add", "home", "https://coon.example.com"); code != ExitOK {
		t.Fatalf("first add failed: %s", stderr)
	}
	stdout, stderr, code := run(t, "server", "add", "home", "https://other.example.com")
	if code != ExitFailure {
		t.Errorf("duplicate add exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "already exists") {
		t.Errorf("stderr = %q, want an already-exists error", stderr)
	}
	if stdout != "" {
		t.Errorf("duplicate add wrote %q to stdout", stdout)
	}
	registry, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(registry.Servers) != 1 || registry.Servers[0].URL != "https://coon.example.com" {
		t.Errorf("duplicate add modified the registry: %+v", registry.Servers)
	}
}

func TestServerListCorruptConfig(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(config.ConfigPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, stderr, code := run(t, "server", "list")
	if code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr, "config.json invalid") {
		t.Errorf("stderr = %q, want the config-invalid message", stderr)
	}
}
