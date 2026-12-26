package procmeta

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveAppIdentity(t *testing.T) {
	// Flatpak app inside bwrap.
	fp := ResolveAppIdentity("/usr/bin/bwrap", "0::/user.slice/user-1001.slice/user@1001.service/app.slice/app-flatpak-org.mozilla.firefox-9123.scope\n", nil, "bwrap")
	if fp.PackageName != "org.mozilla.firefox" || fp.Origin != "flatpak" {
		t.Fatalf("unexpected flatpak identity: %+v", fp)
	}

	// Steam/Proton game.
	st := ResolveAppIdentity("/home/alex/.local/share/Steam/proton/wine64-preloader", "", map[string]string{"SteamAppId": "1091500"}, "explorer.exe")
	if st.PackageName != "steam.app.1091500" || st.Origin != "steam" {
		t.Fatalf("unexpected steam identity: %+v", st)
	}

	// Nested compositor anti-bypass.
	nc := ResolveAppIdentity("/usr/bin/gamescope", "", nil, "gamescope")
	if !nc.NestedCompositor || nc.PackageName != "linux.nested_compositor.gamescope" {
		t.Fatalf("unexpected nested compositor identity: %+v", nc)
	}

	// Portable browser in user home.
	hb := ResolveAppIdentity("/home/alex/Downloads/tor-browser/firefox.real", "", nil, "Tor Browser")
	if hb.Origin != "user_home_binary" {
		t.Fatalf("expected user_home_binary origin, got %+v", hb)
	}
}

func TestAuditCompositorEnvAndShadowing(t *testing.T) {
	alerts := AuditCompositorEnv("gnome-shell", map[string]string{
		"DCONF_PROFILE":   "/home/alex/.fake-dconf",
		"XDG_CONFIG_DIRS": "/home/alex/.fake-xdg",
	})
	if len(alerts) != 2 {
		t.Fatalf("expected 2 bypass alerts, got %v", alerts)
	}

	clean := AuditCompositorEnv("gnome-shell", map[string]string{
		"DCONF_PROFILE":   "user",
		"XDG_CONFIG_DIRS": "/etc/xdg:/usr/share/gnome/xdg",
	})
	if len(clean) != 0 {
		t.Fatalf("expected 0 alerts for clean env, got %v", clean)
	}

	home := t.TempDir()
	shadowDir := filepath.Join(home, ".local", "share", "gnome-shell", "extensions", "phonemon@neoautomata.local")
	if err := os.MkdirAll(shadowDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	shAlerts := CheckUserExtensionShadow(home, "phonemon@neoautomata.local", "phonemon")
	if len(shAlerts) != 1 {
		t.Fatalf("expected 1 shadow alert, got %v", shAlerts)
	}
}

func TestReadProcEnvironAndFileCap(t *testing.T) {
	env := ReadProcEnviron([]byte("FOO=bar\x00EMPTY=\x00=skip\x00MALFORMED\x00SNAP_NAME=firefox\x00"))
	if env["FOO"] != "bar" || env["SNAP_NAME"] != "firefox" || env["EMPTY"] != "" {
		t.Fatalf("unexpected parsed env: %v", env)
	}
	if _, ok := env[""]; ok {
		t.Fatalf("expected empty key to be skipped")
	}

	// Build a file larger than maxProcEnvironBytes and confirm reads stop at the cap.
	var buf bytes.Buffer
	buf.WriteString("FIRST=ok\x00")
	buf.WriteString("PAD=")
	buf.Write(bytes.Repeat([]byte("a"), maxProcEnvironBytes))
	buf.WriteString("\x00AFTER_CAP=should_not_appear\x00")

	p := filepath.Join(t.TempDir(), "environ")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := ReadProcEnvironFile(p)
	if err != nil {
		t.Fatalf("ReadProcEnvironFile: %v", err)
	}
	if got["FIRST"] != "ok" {
		t.Fatalf("expected FIRST=ok, got %q", got["FIRST"])
	}
	if _, exists := got["AFTER_CAP"]; exists {
		t.Fatalf("expected entries past 256 KiB cap to be excluded")
	}
	if _, err := ReadProcEnvironFile(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatalf("expected error for missing environ file")
	}
}
