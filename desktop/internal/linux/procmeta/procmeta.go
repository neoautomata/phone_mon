// Package procmeta resolves authentic Linux application identity and detects anti-bypass
// tampering from /proc metadata (Flatpak, Snap, Steam/Proton, nested compositors, and
// dconf/KDE Kiosk environment overrides).
package procmeta

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxProcEnvironBytes = 256 * 1024

// AppIdentity holds root-verified application metadata for one Linux PID.
type AppIdentity struct {
	PackageName      string
	AppLabel         string
	ExecutablePath   string
	Origin           string // "system", "flatpak", "snap", "steam", or "user_home_binary"
	NestedCompositor bool
}

var nestedCompositorBins = map[string]bool{
	"gamescope": true,
	"cage":      true,
	"weston":    true,
	"xephyr":    true,
	"xvfb":      true,
}

// ResolveAppIdentity inspects cgroup, environ, and exe path to produce an anti-spoof app ID.
func ResolveAppIdentity(exePath, cgroupContent string, env map[string]string, fallbackClass string) AppIdentity {
	base := strings.ToLower(filepath.Base(exePath))
	if nestedCompositorBins[base] {
		return AppIdentity{
			PackageName:      "linux.nested_compositor." + base,
			AppLabel:         "Nested Compositor (" + base + ")",
			ExecutablePath:   exePath,
			Origin:           classifyOrigin(exePath),
			NestedCompositor: true,
		}
	}

	// Flatpak cgroup v2 scope: app-flatpak-org.mozilla.firefox-1234.scope
	if fpID := parseFlatpakCgroup(cgroupContent); fpID != "" {
		return AppIdentity{
			PackageName:    fpID,
			AppLabel:       friendlyLabel(fpID),
			ExecutablePath: exePath,
			Origin:         "flatpak",
		}
	}

	// Snap environment variable.
	if snapName := strings.TrimSpace(env["SNAP_NAME"]); snapName != "" {
		return AppIdentity{
			PackageName:    "snap." + snapName,
			AppLabel:       friendlyLabel(snapName),
			ExecutablePath: exePath,
			Origin:         "snap",
		}
	}

	// Steam / Proton game ID (avoids generic wine64-preloader attribution).
	if steamID := strings.TrimSpace(env["SteamAppId"]); steamID != "" && steamID != "0" {
		return AppIdentity{
			PackageName:    "steam.app." + steamID,
			AppLabel:       "Steam Game " + steamID,
			ExecutablePath: exePath,
			Origin:         "steam",
		}
	}

	pkg := strings.TrimSpace(fallbackClass)
	if pkg == "" {
		pkg = base
	}
	if pkg == "" {
		pkg = "linux.unknown"
	}
	return AppIdentity{
		PackageName:    pkg,
		AppLabel:       friendlyLabel(pkg),
		ExecutablePath: exePath,
		Origin:         classifyOrigin(exePath),
	}
}

// AuditCompositorEnv checks a compositor's environment (gnome-shell or kwin_wayland) for
// DCONF_PROFILE or XDG_CONFIG_DIRS lock-bypass tampering.
func AuditCompositorEnv(compositorName string, env map[string]string) []string {
	var alerts []string
	if dp := strings.TrimSpace(env["DCONF_PROFILE"]); dp != "" {
		if strings.Contains(dp, "/") && !strings.HasPrefix(dp, "/etc/dconf/profile/") {
			alerts = append(alerts, fmt.Sprintf("linux_dconf_profile_bypass:%s:%s", compositorName, dp))
		}
	}
	if xdg := strings.TrimSpace(env["XDG_CONFIG_DIRS"]); xdg != "" {
		hasEtcXdg := false
		for _, part := range strings.Split(xdg, ":") {
			if filepath.Clean(part) == "/etc/xdg" {
				hasEtcXdg = true
				break
			}
		}
		if !hasEtcXdg {
			alerts = append(alerts, fmt.Sprintf("linux_xdg_kiosk_bypass:%s", compositorName))
		}
	}
	return alerts
}

// CheckUserExtensionShadow reports whether a user placed a local GNOME extension or KWin script
// with the same ID to shadow the system-installed bridge.
func CheckUserExtensionShadow(homeDir, gnomeExtUUID, kwinScriptID string) []string {
	var alerts []string
	if homeDir == "" {
		return nil
	}
	if gnomeExtUUID != "" {
		p := filepath.Join(homeDir, ".local", "share", "gnome-shell", "extensions", gnomeExtUUID)
		if _, err := os.Lstat(p); err == nil {
			alerts = append(alerts, "linux_gnome_extension_shadowed:"+gnomeExtUUID)
		}
	}
	if kwinScriptID != "" {
		p := filepath.Join(homeDir, ".local", "share", "kwin", "scripts", kwinScriptID)
		if _, err := os.Lstat(p); err == nil {
			alerts = append(alerts, "linux_kwin_script_shadowed:"+kwinScriptID)
		}
	}
	return alerts
}

// ReadProcEnviron parses a NUL-delimited /proc/<pid>/environ byte slice into a map.
func ReadProcEnviron(raw []byte) map[string]string {
	if len(raw) > maxProcEnvironBytes {
		raw = raw[:maxProcEnvironBytes]
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(string(raw), "\x00") {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

// ReadProcEnvironFile reads at most 256 KiB from a /proc/<pid>/environ file and parses it.
func ReadProcEnvironFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Ignore close error on read-only /proc environ file.
		_ = f.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(f, maxProcEnvironBytes))
	if err != nil {
		return nil, err
	}
	return ReadProcEnviron(raw), nil
}

func parseFlatpakCgroup(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		idx := strings.Index(line, "app-flatpak-")
		if idx < 0 {
			continue
		}
		rest := line[idx+len("app-flatpak-"):]
		rest = strings.TrimSuffix(strings.TrimSpace(rest), ".scope")
		if dash := strings.LastIndexByte(rest, '-'); dash > 0 {
			return rest[:dash]
		}
		return rest
	}
	return ""
}

func classifyOrigin(exePath string) string {
	clean := filepath.Clean(exePath)
	switch {
	case strings.HasPrefix(clean, "/home/"), strings.HasPrefix(clean, "/tmp/"), strings.HasPrefix(clean, "/var/tmp/"):
		return "user_home_binary"
	default:
		return "system"
	}
}

func friendlyLabel(pkg string) string {
	if idx := strings.LastIndexByte(pkg, '.'); idx >= 0 && idx+1 < len(pkg) {
		pkg = pkg[idx+1:]
	}
	if len(pkg) == 0 {
		return "Unknown"
	}
	return strings.ToUpper(pkg[:1]) + pkg[1:]
}
