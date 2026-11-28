//go:build windows

package oauth

import "testing"

func TestWindowsCommandLine(t *testing.T) {
	target := AuthURL("client.apps.googleusercontent.com", DefaultPort, "state")
	got := windowsCommandLine(target)
	want := `cmd.exe /c start "" "` + target + `"`
	if got != want {
		t.Errorf("windowsCommandLine() = %q, want %q", got, want)
	}
}
