package cli

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// run executes the root command in-process and mirrors main's behaviour: on
// error it writes "error: <msg>" to stderr and reports the mapped exit code.
// No network, no config dir access — hermetic by construction.
func run(t *testing.T, args ...string) (stdout, stderr string, code ExitCode) {
	t.Helper()

	var outBuf, errBuf bytes.Buffer
	cmd := NewRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)

	err := cmd.Execute()
	code = ExitCodeFor(err)
	if err != nil {
		fmt.Fprintf(&errBuf, "error: %v\n", err)
	}
	return outBuf.String(), errBuf.String(), code
}

func TestRootCommand(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		wantCode       ExitCode
		stdoutPattern  string
		stdoutContains string
		stderrContains string
	}{
		{
			name:          "version flag",
			args:          []string{"--version"},
			wantCode:      ExitOK,
			stdoutPattern: `\Acoon \S+\n\z`,
		},
		{
			name:           "help flag",
			args:           []string{"--help"},
			wantCode:       ExitOK,
			stdoutContains: "Usage:",
		},
		{
			name:           "unknown command",
			args:           []string{"definitely-not-a-command"},
			wantCode:       ExitFailure,
			stderrContains: "error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr, code := run(t, tt.args...)

			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (stderr: %s)", code, tt.wantCode, stderr)
			}
			if tt.stdoutPattern != "" {
				if !regexp.MustCompile(tt.stdoutPattern).MatchString(stdout) {
					t.Errorf("stdout = %q, want match %q", stdout, tt.stdoutPattern)
				}
			}
			if tt.stdoutContains != "" && !strings.Contains(stdout, tt.stdoutContains) {
				t.Errorf("stdout = %q, want it to contain %q", stdout, tt.stdoutContains)
			}
			if tt.stderrContains != "" && !strings.Contains(stderr, tt.stderrContains) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.stderrContains)
			}
		})
	}
}

func TestRootCommandPersistentFlags(t *testing.T) {
	cmd := NewRootCmd()
	for _, name := range []string{"server", "verbose"} {
		if cmd.PersistentFlags().Lookup(name) == nil {
			t.Errorf("persistent flag --%s not registered", name)
		}
	}
}

func TestExitCodeFor(t *testing.T) {
	errAuth := errors.New("session expired")
	tests := []struct {
		name string
		err  error
		want ExitCode
	}{
		{name: "success", err: nil, want: ExitOK},
		{name: "plain error is failure", err: errors.New("bad config"), want: ExitFailure},
		{name: "wrapped auth error", err: WithExitCode(ExitAuth, errAuth), want: ExitAuth},
		{name: "wrapped forbidden error", err: WithExitCode(ExitForbidden, errAuth), want: ExitForbidden},
		{name: "wrapped conflict error", err: WithExitCode(ExitConflict, errAuth), want: ExitConflict},
		{name: "wrapped network error", err: WithExitCode(ExitNetwork, errAuth), want: ExitNetwork},
		{
			name: "nested wrap keeps code",
			err:  fmt.Errorf("sync app api: %w", WithExitCode(ExitNetwork, errAuth)),
			want: ExitNetwork,
		},
		{name: "nil err ignores code", err: WithExitCode(ExitAuth, nil), want: ExitOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitCodeFor(tt.err); got != tt.want {
				t.Errorf("ExitCodeFor(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}
