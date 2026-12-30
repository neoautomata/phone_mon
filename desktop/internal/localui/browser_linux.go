//go:build linux

package localui

import (
	"fmt"
	"os/exec"
	"strings"
)

// OpenBrowser opens a local PhoneMon UI URL in the user's default browser.
func OpenBrowser(targetURL string) error {
	if !strings.HasPrefix(targetURL, "http://127.0.0.1:") {
		return fmt.Errorf("refusing to open non-loopback URL")
	}
	cmd := exec.Command("xdg-open", targetURL)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		// Reap xdg-open in the background so exited browser launchers do not become zombie processes.
		_ = cmd.Wait()
	}()
	return nil
}
