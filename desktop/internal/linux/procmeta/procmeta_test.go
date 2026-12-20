package procmeta

import (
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
