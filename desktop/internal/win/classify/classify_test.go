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
