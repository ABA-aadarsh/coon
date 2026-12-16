package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/errlog"
)

// runExecute mirrors Execute's production path (ExecuteC + recordFailure) so
// the logging hook itself is under test, not a re-implementation of it.
func runExecute(t *testing.T, args ...string) error {
	t.Helper()
	root := NewRootCmd()
	root.SetArgs(args)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	executed, err := root.ExecuteC()
	if err != nil {
		recordFailure(executed, err)
	}
	return err
}

// TestRecordsAuthFailureOnWhoami covers the happy path of the hook: a real
// command failure lands in the log with the right command path, exit code,
// class and server name.
func TestRecordsAuthFailureOnWhoami(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "work", "https://coon.invalid")

	if code := ExitCodeFor(runExecute(t, "whoami")); code != ExitAuth {
		t.Fatalf("exit = %d, want %d", code, ExitAuth)
	}
	entries, err := errlog.Load()
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v (err %v), want exactly 1", entries, err)
	}
	e := entries[0]
	if e.Cmd != "whoami" || e.Code != 2 || e.Class != "auth" || e.Server != "work" {
		t.Errorf("entry = %+v, want cmd whoami / code 2 / class auth / server work", e)
	}
	if _, err := time.Parse(time.RFC3339, e.Ts); err != nil {
		t.Errorf("ts %q is not RFC3339: %v", e.Ts, err)
	}
}

// TestRecordedEntryOmitsArguments is the privacy guarantee: positional and
// flag arguments (here an email) never reach the log file.
func TestRecordedEntryOmitsArguments(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	registerServer(t, "work", "https://coon.invalid")

	const email = "someone@example.com"
	if err := runExecute(t, "admin", "slot", "add", email, "--server", "ghost"); err == nil {
		t.Fatal("unknown --server must fail")
	}
	raw, err := os.ReadFile(errlog.Path())
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(raw), email) {
		t.Errorf("log leaked an argument: %s", raw)
	}
	entries, _ := errlog.Load()
	if len(entries) != 1 || entries[0].Cmd != "admin slot add" {
		t.Fatalf("entries = %+v, want one 'admin slot add'", entries)
	}
}

func TestRecordFailureEnvOptOut(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	t.Setenv(errorLogEnvVar, "1")

	if err := runExecute(t, "whoami"); err == nil {
		t.Fatal("whoami without a server must fail")
	}
	if _, err := os.Stat(errlog.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log file created despite %s=1", errorLogEnvVar)
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"api code", failure(&api.Error{Code: "CONFLICT", Message: "diverged"}), "api:CONFLICT"},
		{"auth", WithExitCode(ExitAuth, errors.New("expired")), "auth"},
		{"forbidden", WithExitCode(ExitForbidden, errors.New("no scope")), "forbidden"},
		{"conflict", WithExitCode(ExitConflict, errors.New("cas")), "conflict"},
		{"network", &url.Error{Op: "Get", URL: "https://x", Err: errors.New("dial")}, "network"},
		{"config default", errors.New("bad .coon"), "config"},
	}
	for _, tc := range cases {
		if got := classifyError(tc.err); got != tc.want {
			t.Errorf("%s: classifyError = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCommandPath(t *testing.T) {
	root := NewRootCmd()
	admin, _, err := root.Find([]string{"admin", "slot", "add"})
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got := commandPath(admin); got != "admin slot add" {
		t.Errorf("commandPath = %q, want %q", got, "admin slot add")
	}
	if got := commandPath(root); got != "coon" {
		t.Errorf("root commandPath = %q, want coon", got)
	}
	if got := commandPath(nil); got != "(unknown)" {
		t.Errorf("nil commandPath = %q, want (unknown)", got)
	}
}

// seedErrors writes n entries with the given class/cmd/server and minute-old
// timestamps ending at now.
func seedErrors(t *testing.T, spec ...errlog.Entry) {
	t.Helper()
	for _, e := range spec {
		if err := errlog.Append(e); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func entryOffset(d time.Duration, class, cmd string) errlog.Entry {
	return errlog.Entry{
		Ts: time.Now().UTC().Add(d).Format(time.RFC3339), Version: "t",
		Cmd: cmd, Server: "work", Code: 2, Class: class, Err: class + " boom",
	}
}

func TestErrorsTopAggregates(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	seedErrors(t,
		entryOffset(-3*time.Minute, "auth", "whoami"),
		entryOffset(-2*time.Minute, "auth", "whoami"),
		entryOffset(-1*time.Minute, "network", "sync"),
	)

	stdout, stderr, code := run(t, "errors", "--top")
	if code != ExitOK {
		t.Fatalf("exit = %d (stderr %s)", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 { // header + two groups
		t.Fatalf("rows:\n%s", stdout)
	}
	if !strings.HasPrefix(lines[1], "2") || !strings.Contains(lines[1], "auth") {
		t.Errorf("top row = %q, want count 2 class auth first", lines[1])
	}
}

func TestErrorsRecentNewestFirstAndJSON(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	seedErrors(t,
		entryOffset(-2*time.Minute, "auth", "whoami"),
		entryOffset(-1*time.Minute, "network", "sync"),
	)

	stdout, _, code := run(t, "errors", "--json")
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	var entries []errlog.Entry
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil {
		t.Fatalf("json: %v (%s)", err, stdout)
	}
	if len(entries) != 2 || entries[0].Class != "network" {
		t.Errorf("entries = %+v, want newest (network) first", entries)
	}
}

func TestErrorsSinceFilter(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	seedErrors(t,
		entryOffset(-30*24*time.Hour, "auth", "whoami"),
		entryOffset(-10*time.Minute, "network", "sync"),
	)

	stdout, _, code := run(t, "errors", "--since", "24h", "--json")
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	var entries []errlog.Entry
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil {
		t.Fatalf("json: %v", err)
	}
	if len(entries) != 1 || entries[0].Class != "network" {
		t.Errorf("entries = %+v, want only the recent one", entries)
	}
}

func TestErrorsClear(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	seedErrors(t, entryOffset(-time.Minute, "auth", "whoami"))

	stdout, stderr, code := run(t, "errors", "--clear")
	if code != ExitOK || !strings.Contains(stdout, "cleared 1") {
		t.Fatalf("clear = %q (exit %d, stderr %s)", stdout, code, stderr)
	}
	stdout, _, code = run(t, "errors")
	if code != ExitOK || !strings.Contains(stdout, "no failures logged yet") {
		t.Fatalf("after clear = %q (exit %d)", stdout, code)
	}
}

func TestErrorsEmptyState(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	stdout, _, code := run(t, "errors")
	if code != ExitOK || !strings.Contains(stdout, "no failures logged yet") {
		t.Fatalf("empty = %q (exit %d)", stdout, code)
	}
}

func TestErrorsBadSince(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	_, stderr, code := run(t, "errors", "--since", "nonsense")
	if code != ExitFailure || !strings.Contains(stderr, "--since") {
		t.Fatalf("bad since = exit %d stderr %q", code, stderr)
	}
}

func TestParseSince(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"30m", 30 * time.Minute, true},
		{"24h", 24 * time.Hour, true},
		{"7d", 7 * 24 * time.Hour, true},
		{"0", 0, false},
		{"-5h", 0, false},
		{"0d", 0, false},
		{"x", 0, false},
	}
	for _, tc := range cases {
		got, err := parseSince(tc.raw)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("parseSince(%q) = (%v, %v), want %v", tc.raw, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("parseSince(%q) = %v, want error", tc.raw, got)
		}
	}
}

// TestExecuteHookRegistersViaExecuteC pins the assumption behind the Execute
// hook: ExecuteC hands recordFailure the leaf command that failed, not the
// root, so the log's cmd field is always the real command path.
func TestExecuteHookRegistersViaExecuteC(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	root := NewRootCmd()
	var buf bytes.Buffer
	root.SetArgs([]string{"whoami"})
	root.SetOut(io.Discard)
	root.SetErr(&buf)
	executed, err := root.ExecuteC()
	if err == nil {
		t.Fatal("want failure")
	}
	// executed must be the whoami leaf, proving ExecuteC reports the right
	// command to recordFailure.
	if executed == nil || executed.Name() != "whoami" {
		t.Fatalf("executed = %v", executed)
	}
}
