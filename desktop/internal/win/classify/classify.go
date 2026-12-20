// Package classify implements pure-logic Windows telemetry classifiers for audio outputs,
// PiP windows, hotspot/tethering adapters, bypass environments, and Event ID 4616 clock audits.
package classify

import (
	"fmt"
	"path/filepath"
	"strings"
)

// EndpointFormFactor mirrors Windows PKEY_AudioEndpoint_FormFactor values.
const (
	FormFactorSpeakers                  = 2
	FormFactorHeadphones                = 3
	FormFactorHeadset                   = 6
	FormFactorDigitalAudioDisplayDevice = 10
)

// AudioOutput maps a Windows WASAPI render endpoint's PnP instance ID and form factor
// to PhoneMon's audio_output enum ("earphones_bt", "earphones_wired", "speaker", or "other").
func AudioOutput(instanceID string, formFactor int) string {
	upper := strings.ToUpper(instanceID)
	isBT := strings.Contains(upper, "BTHENUM") || strings.Contains(upper, "BTHHFENUM")
	if isBT {
		if formFactor == FormFactorSpeakers {
			return "speaker"
		}
		return "earphones_bt"
	}
	switch formFactor {
	case FormFactorHeadphones, FormFactorHeadset:
		return "earphones_wired"
	case FormFactorSpeakers, FormFactorDigitalAudioDisplayDevice:
		return "speaker"
	default:
		return "other"
	}
}

// WindowInfo describes one top-level Windows HWND candidate for PiP detection.
type WindowInfo struct {
	ProcessName string
	Title       string
	Visible     bool
	Minimized   bool
	Cloaked     bool // DWMWA_CLOAKED != 0 (hidden UWP or another Virtual Desktop)
	Topmost     bool // WS_EX_TOPMOST
	NoActivate  bool // WS_EX_NOACTIVATE (tooltips/popups)
	Width       int
	Height      int
	MonitorArea int
}

var pipCandidateProcesses = map[string]bool{
	"chrome.exe":               true,
	"msedge.exe":               true,
	"firefox.exe":              true,
	"brave.exe":                true,
	"opera.exe":                true,
	"vlc.exe":                  true,
	"mpv.exe":                  true,
	"applicationframehost.exe": true,
}

// IsPiPWindow reports whether w matches a floating Picture-in-Picture overlay.
func IsPiPWindow(w WindowInfo) bool {
	if !w.Visible || w.Minimized || w.Cloaked || !w.Topmost || w.NoActivate {
		return false
	}
	if w.Width < 120 || w.Height < 80 {
		return false
	}
	if w.MonitorArea > 0 {
		area := w.Width * w.Height
		if area*100 >= w.MonitorArea*45 {
			return false
		}
	}
	proc := strings.ToLower(winBase(w.ProcessName))
	if !pipCandidateProcesses[proc] {
		return false
	}
	lowerTitle := strings.ToLower(w.Title)
	if strings.Contains(lowerTitle, "picture-in-picture") || strings.Contains(lowerTitle, "picture in picture") {
		return true
	}
	// Document PiP and UWP CompactOverlay use arbitrary page/app titles; accept small topmost windows.
	return w.MonitorArea > 0 && (w.Width*w.Height)*100 <= w.MonitorArea*35
}

// Event4616 holds parsed fields from Windows Security Event ID 4616 ("The system time was changed").
type Event4616 struct {
	SubjectUserSID string
	ProcessName    string
	PreviousTimeMs int64
	NewTimeMs      int64
}

// EvaluateEvent4616 returns an integrity alert when a time change exceeds thresholdMs
// and is not a benign small W32Time NTP adjustment. Unmonitored non-system admin SIDs
// are ignored to protect parent privacy unless drift exceeds thresholdMs.
func EvaluateEvent4616(ev Event4616, allowedSIDs map[string]bool, thresholdMs int64) (string, bool) {
	if thresholdMs <= 0 {
		thresholdMs = 5 * 60 * 1000
	}
	deltaMs := ev.NewTimeMs - ev.PreviousTimeMs
	absDelta := deltaMs
	if absDelta < 0 {
		absDelta = -absDelta
	}
	if absDelta <= thresholdMs {
		return "", false
	}
	proc := strings.ToLower(winBase(ev.ProcessName))
	isW32Time := strings.Contains(proc, "svchost.exe") && strings.EqualFold(ev.SubjectUserSID, "S-1-5-19")
	if isW32Time {
		// Large W32Time step (> 5m) indicates NTP corrected a BIOS/RTC clock edit.
		return fmt.Sprintf("win_ntp_corrected_bios_drift:%ds", deltaMs/1000), true
	}
	if allowedSIDs[ev.SubjectUserSID] {
		return fmt.Sprintf("win_event_4616_clock_change:%ds", deltaMs/1000), true
	}
	return "", false
}

// BypassEnvironment classifies processes that hide inner apps from Windows host tracking
// (WSL2, Windows Sandbox, VirtualBox, VMware).
func BypassEnvironment(exePath string) (string, bool) {
	base := strings.ToLower(winBase(exePath))
	switch base {
	case "msrdc.exe", "wslhost.exe", "wsl.exe":
		return "win_bypass_wsl2:" + base, true
	case "windowssandbox.exe", "windowssandboxclient.exe":
		return "win_bypass_sandbox:" + base, true
	case "virtualboxvm.exe", "vmware-vmx.exe":
		return "win_bypass_vm:" + base, true
	default:
		return "", false
	}
}

func winBase(p string) string {
	if idx := strings.LastIndexAny(p, `\/`); idx >= 0 && idx+1 < len(p) {
		return p[idx+1:]
	}
	return filepath.Base(p)
}

// IsMobileHotspotActive requires either WinRT TetheringOperationalState == "On" OR
// icssvc running with a Wi-Fi Direct Virtual Adapter assigned an ICS IPv4 address
// (192.168.137.x) so Miracast wireless display does not trigger false positives.
func IsMobileHotspotActive(winrtOn, icssvcRunning, wifiDirectUp bool, ipv4Addr string) bool {
	if winrtOn {
		return true
	}
	return icssvcRunning && wifiDirectUp && strings.HasPrefix(strings.TrimSpace(ipv4Addr), "192.168.137.")
}

// ClassifyAdapter classifies a Windows network adapter description into USB tethering or VPN bypass.
func ClassifyAdapter(description string) (isUSBTether, isVPN bool) {
	lower := strings.ToLower(description)
	if strings.Contains(lower, "remote ndis") ||
		strings.Contains(lower, "apple mobile device ethernet") ||
		strings.Contains(lower, "usbaapl") ||
		strings.Contains(lower, "android usb ethernet") {
		return true, false
	}
	if strings.Contains(lower, "wireguard") ||
		strings.Contains(lower, "wintun") ||
		strings.Contains(lower, "tap-windows") ||
		strings.Contains(lower, "tailscale") ||
		strings.Contains(lower, "cloudflare warp") {
		return false, true
	}
	return false, false
}
