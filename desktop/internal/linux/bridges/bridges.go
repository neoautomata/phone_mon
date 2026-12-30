// Package bridges embeds and installs system-wide GNOME Shell, KDE Plasma 6 KWin,
// and systemd assets for Linux desktop monitoring.
package bridges

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
		if err := installFileAtomic(f.dst, raw, f.mode); err != nil {
			return fmt.Errorf("install %s: %w", f.dst, err)
		}
	}
	return nil
}

func installFileAtomic(dst string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	if info, err := os.Lstat(dst); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("target path %s must not be a symlink", dst)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("target path %s must be a regular file", dst)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", dst, err)
	}

	tmp, err := os.CreateTemp(dir, ".phonemon-bridge-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			// Ignore remove error because the primary write or rename error takes precedence.
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		// Ignore close error because the chmod error takes precedence.
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		// Ignore close error because the write error takes precedence.
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		// Ignore close error because the sync error takes precedence.
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", dst, err)
	}
	committed = true
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		// Windows FlushFileBuffers rejects directory handles with ERROR_ACCESS_DENIED.
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
