package classify

import (
	"strings"
	"testing"
)

func TestAudioOutput(t *testing.T) {
	cases := []struct {
		instanceID string
		formFactor int
		want       string
	}{
		{`SWD\MMDEVAPI\{0.0.0.0}\BTHENUM\DEV_1234`, FormFactorHeadphones, "earphones_bt"},
		{`SWD\MMDEVAPI\BTHENUM\DEV_5678`, FormFactorSpeakers, "speaker"},
		{`SWD\MMDEVAPI\BTHHFENUM\DEV_9999`, FormFactorHeadset, "earphones_bt"},
		{`SWD\MMDEVAPI\BTHHFENUM\DEV_9999`, FormFactorSpeakers, "speaker"},
		{`HDAUDIO\FUNC_01`, FormFactorHeadset, "earphones_wired"},
		{`HDAUDIO\FUNC_01`, FormFactorDigitalAudioDisplayDevice, "speaker"},
		{`HDAUDIO\FUNC_01`, 0, "other"},
		{`USB\VID_1234&PID_5678`, 99, "other"},
	}
	for _, tc := range cases {
		if got := AudioOutput(tc.instanceID, tc.formFactor); got != tc.want {
			t.Errorf("AudioOutput(%q, %d) = %q, want %q", tc.instanceID, tc.formFactor, got, tc.want)
		}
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

	// Document PiP and UWP CompactOverlay boundary checks with arbitrary titles.
	docPiP := WindowInfo{
		ProcessName: `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		Title:       "YouTube - Custom Document Player",
		Visible:     true,
		Topmost:     true,
		Width:       700,
		Height:      500, // 350,000 / 1,000,000 = 35% (boundary inclusive)
		MonitorArea: 1_000_000,
	}
	if !IsPiPWindow(docPiP) {
		t.Fatalf("expected 35%% Document PiP window to match")
	}
	docPiPTooLarge := docPiP
	docPiPTooLarge.Width = 701 // 350,500 / 1,000,000 = 35.05% (> 35% cap for non-PiP title)
	if IsPiPWindow(docPiPTooLarge) {
		t.Fatalf("expected >35%% Document PiP window without PiP title to be rejected")
	}
	docPiPNoMonitorArea := docPiP
	docPiPNoMonitorArea.MonitorArea = 0
	if IsPiPWindow(docPiPNoMonitorArea) {
		t.Fatalf("expected Document PiP without MonitorArea to be rejected")
	}
	tooSmall := base
	tooSmall.Width = 119
	if IsPiPWindow(tooSmall) {
		t.Fatalf("expected narrow window (<120px) to be rejected")
	}
	nonCandidate := base
	nonCandidate.ProcessName = `C:\Windows\System32\notepad.exe`
	if IsPiPWindow(nonCandidate) {
		t.Fatalf("expected non-candidate process to be rejected")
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

	// Unmonitored parent/admin SID is ignored to protect parent privacy.
	if alert, ok := EvaluateEvent4616(Event4616{
		SubjectUserSID: "S-1-5-21-9999",
		ProcessName:    `C:\Windows\System32\timedate.cpl`,
		PreviousTimeMs: base,
		NewTimeMs:      base + 60*minMs,
	}, allowed, 0); ok || alert != "" {
		t.Fatalf("unmonitored SID must not alert, got (%q, %v)", alert, ok)
	}

	// Miracast brings up Wi-Fi Direct without 192.168.137.x ICS IP. It must not trigger hotspot.
	if IsMobileHotspotActive(false, true, true, "169.254.10.2") {
		t.Fatalf("Miracast link-local IP must not classify as Mobile Hotspot")
	}
	if !IsMobileHotspotActive(false, true, true, "192.168.137.1") {
		t.Fatalf("ICS 192.168.137.1 must classify as Mobile Hotspot")
	}
}

func TestBypassEnvironment(t *testing.T) {
	cases := []struct {
		exe    string
		want   string
		wantOK bool
	}{
		{`C:\Windows\System32\wsl.exe`, "win_bypass_wsl2:wsl.exe", true},
		{`C:\Program Files\WSL\msrdc.exe`, "win_bypass_wsl2:msrdc.exe", true},
		{`C:\Windows\System32\WindowsSandboxClient.exe`, "win_bypass_sandbox:windowssandboxclient.exe", true},
		{`C:\Program Files\Oracle\VirtualBox\VirtualBoxVM.exe`, "win_bypass_vm:virtualboxvm.exe", true},
		{`C:\Program Files\VMware\vmware-vmx.exe`, "win_bypass_vm:vmware-vmx.exe", true},
		{`C:\Program Files\Mozilla Firefox\firefox.exe`, "", false},
	}
	for _, tc := range cases {
		got, ok := BypassEnvironment(tc.exe)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("BypassEnvironment(%q) = (%q, %v), want (%q, %v)", tc.exe, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestClassifyAdapter(t *testing.T) {
	cases := []struct {
		desc       string
		wantTether bool
		wantVPN    bool
	}{
		{"Remote NDIS based Internet Sharing Device", true, false},
		{"Apple Mobile Device Ethernet", true, false},
		{"Android USB Ethernet/RNDIS", true, false},
		{"WireGuard Tunnel", false, true},
		{"Wintun Userspace Tunnel", false, true},
		{"Tailscale Tunnel", false, true},
		{"Cloudflare WARP", false, true},
		{"Intel(R) Wi-Fi 6E AX211 160MHz", false, false},
	}
	for _, tc := range cases {
		tether, vpn := ClassifyAdapter(tc.desc)
		if tether != tc.wantTether || vpn != tc.wantVPN {
			t.Errorf("ClassifyAdapter(%q) = (%v, %v), want (%v, %v)", tc.desc, tether, vpn, tc.wantTether, tc.wantVPN)
		}
	}
}
