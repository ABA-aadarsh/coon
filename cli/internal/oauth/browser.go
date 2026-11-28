//go:build !windows

package oauth

import (
	"fmt"
	"os/exec"
	"runtime"
)

// OpenBrowser opens target in the user's default browser: `open` on macOS and
// `xdg-open` elsewhere. A failure wraps ErrOpenBrowser so the caller can print
// the URL for a manual open instead.
//
// The launcher is started detached — login does not wait for the browser to
// exit — and reaped in the background.
func OpenBrowser(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "linux":
		cmd = exec.Command("xdg-open", target)
	default:
		return fmt.Errorf("%w: unsupported platform %s", ErrOpenBrowser, runtime.GOOS)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %v", ErrOpenBrowser, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
