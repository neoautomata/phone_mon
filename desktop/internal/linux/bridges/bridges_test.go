package bridges

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallAllWritesAllBridges(t *testing.T) {
	root := t.TempDir()
	if err := InstallAll(root); err != nil {
		t.Fatalf("InstallAll: %v", err)
	}
	expected := []string{
		"usr/share/gnome-shell/extensions/phonemon@neoautomata.local/metadata.json",
		"usr/share/gnome-shell/extensions/phonemon@neoautomata.local/extension.js",
		"etc/dconf/db/local.d/00-phonemon",
		"etc/dconf/db/local.d/locks/00-phonemon",
		"usr/share/kwin/scripts/phonemon/metadata.json",
		"usr/share/kwin/scripts/phonemon/contents/code/main.js",
		"etc/xdg/kwinrc.d/phonemon.conf",
		"etc/systemd/system/phonemon-agentd.service",
	}
	for _, rel := range expected {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("expected installed file %s: %v", rel, err)
		}
	}
}
