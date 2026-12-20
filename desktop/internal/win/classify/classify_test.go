package classify

import (
	"strings"
	"testing"
)

func TestAudioOutput(t *testing.T) {
	if got := AudioOutput(`SWD\MMDEVAPI\{0.0.0.0}\BTHENUM\DEV_1234`, FormFactorHeadphones); got != "earphones_bt" {
		t.Fatalf("got %q, want earphones_bt", got)
	}
	if got := AudioOutput(`SWD\MMDEVAPI\BTHENUM\DEV_5678`, FormFactorSpeakers); got != "speaker" {
		t.Fatalf("got %q, want speaker", got)
	}
	if got := AudioOutput(`HDAUDIO\FUNC_01`, FormFactorHeadset); got != "earphones_wired" {
		t.Fatalf("got %q, want earphones_wired", got)
	}
	if got := AudioOutput(`HDAUDIO\FUNC_01`, FormFactorDigitalAudioDisplayDevice); got != "speaker" {
		t.Fatalf("got %q, want speaker", got)
	}
}

func TestIsPiPWindowFiltersCloakedAndOversized(t *testing.T) {
	base := WindowInfo{
		ProcessName: `C:\Program Files\Mozilla Firefox\firefox.exe`,
		Title:       "Picture-in-Picture",
		Visible:     true,
		Topmost:     true,
		Width:       480,
		Height:      270,
		MonitorArea: 1920 * 1080,
	}
	if !IsPiPWindow(base) {
		t.Fatalf("expected valid Firefox PiP window to match")
	}
	cloaked := base
	cloaked.Cloaked = true
	if IsPiPWindow(cloaked) {
		t.Fatalf("cloaked window on another virtual desktop must not match")
	}
	oversized := base
	oversized.Width = 1600
	oversized.Height = 900
	if IsPiPWindow(oversized) {
		t.Fatalf("oversized window must not match PiP")
	}
}

func TestEvaluateEvent4616AndHotspot(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60_000
	allowed := map[string]bool{"S-1-5-21-1001": true}

	// Small W32Time NTP adjustment is ignored.
	if _, ok := EvaluateEvent4616(Event4616{
		SubjectUserSID: "S-1-5-19",
		ProcessName:    `C:\Windows\System32\svchost.exe`,
		PreviousTimeMs: base,
		NewTimeMs:      base + 2000,
	}, allowed, 5*minMs); ok {
		t.Fatalf("benign W32Time drift must not alert")
	}

	// Large W32Time step (> 5m) flags BIOS/RTC drift correction.
	alert, ok := EvaluateEvent4616(Event4616{
		SubjectUserSID: "S-1-5-19",
		ProcessName:    `C:\Windows\System32\svchost.exe`,
		PreviousTimeMs: base + 120*minMs,
		NewTimeMs:      base,
	}, allowed, 5*minMs)
	if !ok || !strings.HasPrefix(alert, "win_ntp_corrected_bios_drift:") {
		t.Fatalf("got (%q, %v), want win_ntp_corrected_bios_drift", alert, ok)
	}

	// Miracast brings up Wi-Fi Direct without 192.168.137.x ICS IP; must not trigger hotspot.
	if IsMobileHotspotActive(false, true, true, "169.254.10.2") {
		t.Fatalf("Miracast link-local IP must not classify as Mobile Hotspot")
	}
	if !IsMobileHotspotActive(false, true, true, "192.168.137.1") {
		t.Fatalf("ICS 192.168.137.1 must classify as Mobile Hotspot")
	}
}
