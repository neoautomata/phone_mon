package bridges

import (
	"os"
	"path/filepath"
	"strings"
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
		"etc/xdg/autostart/phonemon-tray.desktop",
	}
	for _, rel := range expected {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("expected installed file %s: %v", rel, err)
		}
	}

	dconfBytes, err := os.ReadFile(filepath.Join(root, "etc/dconf/db/local.d/00-phonemon"))
	if err != nil {
		t.Fatalf("read dconf file: %v", err)
	}
	if !strings.Contains(string(dconfBytes), "disabled-extensions=@as []") {
		t.Fatalf("expected GVariant typed empty array in 00-phonemon, got:\n%s", string(dconfBytes))
	}

	unitBytes, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/phonemon-agentd.service"))
	if err != nil {
		t.Fatalf("read systemd unit: %v", err)
	}
	unitText := string(unitBytes)
	if !strings.Contains(unitText, "/etc/dconf/db ") || strings.Contains(unitText, "/etc/dconf/db/local.d") {
		t.Fatalf("expected ReadWritePaths to grant /etc/dconf/db for dconf update, got:\n%s", unitText)
	}
	if !strings.Contains(unitText, "/etc/xdg/autostart") {
		t.Fatalf("expected ReadWritePaths to include /etc/xdg/autostart, got:\n%s", unitText)
	}
}

func TestInstallAllRejectsSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	decoy := filepath.Join(root, "decoy.txt")
	if err := os.WriteFile(decoy, []byte("original"), 0o644); err != nil {
		t.Fatalf("write decoy: %v", err)
	}
	unitDir := filepath.Join(root, "etc/systemd/system")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatalf("mkdir unit dir: %v", err)
	}
	target := filepath.Join(unitDir, "phonemon-agentd.service")
	if err := os.Symlink(decoy, target); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	if err := InstallAll(root); err == nil {
		t.Fatalf("expected InstallAll to reject symlink target %s", target)
	}
	got, err := os.ReadFile(decoy)
	if err != nil {
		t.Fatalf("read decoy: %v", err)
	}
	if string(got) != "original" {
		t.Fatalf("symlink target was overwritten: got %q", string(got))
	}
}
