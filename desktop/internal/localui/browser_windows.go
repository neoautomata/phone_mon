//go:build windows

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
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL).Start()
}
