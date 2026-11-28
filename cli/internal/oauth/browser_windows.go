//go:build windows

package oauth

import (
	"fmt"
	"os/exec"
	"syscall"
)

// OpenBrowser opens target in the user's default browser with
// `cmd.exe /c start "" <url>`. A failure wraps ErrOpenBrowser so the caller can
// print the URL for a manual open instead.
//
// The command line is passed raw with the URL explicitly quoted: a Go-built
// argument list only quotes arguments containing spaces or tabs, and cmd.exe
// treats an unquoted "&" as a command separator — which the authorize URL's
// query string is full of. See TestWindowsCommandLine.
func OpenBrowser(target string) error {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: windowsCommandLine(target)}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %v", ErrOpenBrowser, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// windowsCommandLine is the raw cmd.exe line that hands target to the default
// browser. It is separate so the quoting rule can be asserted without launching
// anything.
func windowsCommandLine(target string) string {
	return `cmd.exe /c start "" "` + target + `"`
}
