// Package uihelper implements the Windows per-session foreground window and PiP collector
// and its pure event normalization logic.
package uihelper

import (
	"path/filepath"
	"strings"
	"unicode"

	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/classify"
)

// IdleThresholdMs marks a Windows session idle after 5 minutes without keyboard or mouse input.
const IdleThresholdMs int64 = 5 * 60 * 1000

// Event is one newline-delimited JSON message emitted by `phonemon-winservice.exe ui-helper`.
type Event struct {
	Type     string `json:"type"` // "focus" or "keepalive"
	TSMs     int64  `json:"ts_ms"`
	AppID    string `json:"app_id,omitempty"`
	AppLabel string `json:"app_label,omitempty"`
	ExePath  string `json:"exe_path,omitempty"`
	PID      uint32 `json:"pid,omitempty"`
	PipAppID string `json:"pip_app_id,omitempty"`
	PipLabel string `json:"pip_label,omitempty"`
	IdleMs   int64  `json:"idle_ms,omitempty"`
}

var knownAppLabels = map[string]string{
	"chrome.exe":               "Google Chrome",
	"msedge.exe":               "Microsoft Edge",
	"firefox.exe":              "Firefox",
	"brave.exe":                "Brave",
	"opera.exe":                "Opera",
	"vivaldi.exe":              "Vivaldi",
	"code.exe":                 "VS Code",
	"explorer.exe":             "File Explorer",
	"windowsterminal.exe":      "Windows Terminal",
	"powershell.exe":           "PowerShell",
	"pwsh.exe":                 "PowerShell",
	"cmd.exe":                  "Command Prompt",
	"notepad.exe":              "Notepad",
	"mspaint.exe":              "Paint",
	"calc.exe":                 "Calculator",
	"calculatorapp.exe":        "Calculator",
	"discord.exe":              "Discord",
	"spotify.exe":              "Spotify",
	"vlc.exe":                  "VLC",
	"mpv.exe":                  "mpv",
	"steam.exe":                "Steam",
	"steamwebhelper.exe":       "Steam",
	"robloxplayerbeta.exe":     "Roblox",
	"robloxstudiobeta.exe":     "Roblox Studio",
	"minecraft.windows.exe":    "Minecraft",
	"javaw.exe":                "Java App",
	"winword.exe":              "Microsoft Word",
	"excel.exe":                "Microsoft Excel",
	"powerpnt.exe":             "Microsoft PowerPoint",
	"onenote.exe":              "OneNote",
	"ms-teams.exe":             "Microsoft Teams",
	"teams.exe":                "Microsoft Teams",
	"zoom.exe":                 "Zoom",
	"obs64.exe":                "OBS Studio",
	"photos.exe":               "Photos",
	"microsoft.photos.exe":     "Photos",
	"winstore.app.exe":         "Microsoft Store",
	"systemsettings.exe":       "Settings",
	"taskmgr.exe":              "Task Manager",
	"epicgameslauncher.exe":    "Epic Games",
	"battle.net.exe":           "Battle.net",
	"applicationframehost.exe": "Windows App",
}

// NormalizeApp converts a Windows executable path into a stable package_name and display label.
func NormalizeApp(exePath string) (pkgName, appLabel string) {
	base := winBase(strings.TrimSpace(exePath))
	if base == "" || base == "." || base == "/" || base == `\` {
		return "", ""
	}
	lower := strings.ToLower(base)
	pkgName = "win." + lower
	if label, ok := knownAppLabels[lower]; ok {
		return pkgName, label
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		stem = base
	}
	return pkgName, humanizeStem(stem)
}

func winBase(p string) string {
	if idx := strings.LastIndexAny(p, `\/`); idx >= 0 && idx+1 < len(p) {
		return p[idx+1:]
	}
	return filepath.Base(p)
}

func humanizeStem(stem string) string {
	parts := strings.FieldsFunc(stem, func(r rune) bool {
		return r == '_' || r == '-' || r == '.' || unicode.IsSpace(r)
	})
	if len(parts) == 0 {
		return stem
	}
	for i, part := range parts {
		runes := []rune(part)
		if len(runes) == 0 {
			continue
		}
		if len(runes) <= 3 && isAllUpper(runes) {
			parts[i] = string(runes)
			continue
		}
		runes[0] = unicode.ToUpper(runes[0])
		parts[i] = string(runes)
	}
	return strings.Join(parts, " ")
}

func isAllUpper(runes []rune) bool {
	for _, r := range runes {
		if unicode.IsLetter(r) && !unicode.IsUpper(r) {
			return false
		}
	}
	return true
}

// ApplyEvent feeds one ui-helper Event into eng for accountID.
// It returns a non-empty bypass alert string when a bypass environment (WSL2, Sandbox, VM) is focused.
func ApplyEvent(accountID string, ev Event, eng *tracker.Engine, nowMs int64) string {
	if eng == nil || accountID == "" {
		return ""
	}
	if ev.Type != "focus" {
		return ""
	}
	if ev.IdleMs >= IdleThresholdMs {
		eng.SetScreenActive(accountID, false, nowMs)
		return ""
	}
	eng.SetScreenActive(accountID, true, nowMs)

	appID := strings.TrimSpace(ev.AppID)
	appLabel := strings.TrimSpace(ev.AppLabel)
	if appID == "" && ev.ExePath != "" {
		appID, appLabel = NormalizeApp(ev.ExePath)
	}
	if appID != "" && appLabel == "" {
		_, appLabel = NormalizeApp(strings.TrimPrefix(appID, "win."))
	}

	eng.SetForeground(accountID, appID, appLabel, nowMs)

	pipID := strings.TrimSpace(ev.PipAppID)
	pipLabel := strings.TrimSpace(ev.PipLabel)
	if pipID != "" && pipID != appID {
		if pipLabel == "" {
			_, pipLabel = NormalizeApp(strings.TrimPrefix(pipID, "win."))
		}
		eng.SetPip(accountID, pipID, pipLabel, appID, appLabel, "accessibility", nowMs)
	} else {
		eng.SetPip(accountID, "", "", "", "", "", nowMs)
	}

	if ev.ExePath != "" {
		if alert, ok := classify.BypassEnvironment(ev.ExePath); ok {
			return alert
		}
	}
	return ""
}
