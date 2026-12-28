// Package bridges embeds and installs system-wide GNOME Shell, KDE Plasma 6 KWin,
// and systemd assets for Linux desktop monitoring.
package bridges

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
)

const (
	GNOMEExtensionUUID = "phonemon@neoautomata.local"
	KWinScriptID       = "phonemon"
)

//go:embed assets/gnome/* assets/kwin/metadata.json assets/kwin/contents/code/main.js assets/kwin/kwinrc-kiosk.ini assets/systemd/phonemon-agentd.service assets/autostart/phonemon-tray.desktop
var assetsFS embed.FS

// InstallAll writes the GNOME extension, dconf locks, KWin script, Kiosk config, and systemd unit
// under rootDir ("/" in production or a temp directory in tests).
func InstallAll(rootDir string) error {
	if rootDir == "" {
		rootDir = "/"
	}
	files := []struct {
		src  string
		dst  string
		mode os.FileMode
	}{
		{
			src:  "assets/gnome/metadata.json",
			dst:  filepath.Join(rootDir, "usr/share/gnome-shell/extensions", GNOMEExtensionUUID, "metadata.json"),
			mode: 0o644,
		},
		{
			src:  "assets/gnome/extension.js",
			dst:  filepath.Join(rootDir, "usr/share/gnome-shell/extensions", GNOMEExtensionUUID, "extension.js"),
			mode: 0o644,
		},
		{
			src:  "assets/gnome/00-phonemon-dconf",
			dst:  filepath.Join(rootDir, "etc/dconf/db/local.d/00-phonemon"),
			mode: 0o644,
		},
		{
			src:  "assets/gnome/00-phonemon-locks",
			dst:  filepath.Join(rootDir, "etc/dconf/db/local.d/locks/00-phonemon"),
			mode: 0o644,
		},
		{
			src:  "assets/kwin/metadata.json",
			dst:  filepath.Join(rootDir, "usr/share/kwin/scripts", KWinScriptID, "metadata.json"),
			mode: 0o644,
		},
		{
			src:  "assets/kwin/contents/code/main.js",
			dst:  filepath.Join(rootDir, "usr/share/kwin/scripts", KWinScriptID, "contents/code/main.js"),
			mode: 0o644,
		},
		{
			src:  "assets/kwin/kwinrc-kiosk.ini",
			dst:  filepath.Join(rootDir, "etc/xdg/kwinrc.d/phonemon.conf"),
			mode: 0o644,
		},
		{
			src:  "assets/systemd/phonemon-agentd.service",
			dst:  filepath.Join(rootDir, "etc/systemd/system/phonemon-agentd.service"),
			mode: 0o644,
		},
		{
			src:  "assets/autostart/phonemon-tray.desktop",
			dst:  filepath.Join(rootDir, "etc/xdg/autostart/phonemon-tray.desktop"),
			mode: 0o644,
		},
	}

	for _, f := range files {
		raw, err := assetsFS.ReadFile(f.src)
		if err != nil {
			return fmt.Errorf("read embedded %s: %w", f.src, err)
		}
		if err := os.MkdirAll(filepath.Dir(f.dst), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(f.dst), err)
		}
		if err := os.WriteFile(f.dst, raw, f.mode); err != nil {
			return fmt.Errorf("write %s: %w", f.dst, err)
		}
	}
	return nil
}
