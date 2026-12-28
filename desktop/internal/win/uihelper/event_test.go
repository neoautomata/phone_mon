package uihelper

import (
	"encoding/json"
	"testing"

	"phone_mon/desktop/internal/tracker"
)

func TestNormalizeApp(t *testing.T) {
	tests := []struct {
		exePath   string
		wantPkg   string
		wantLabel string
	}{
		{
			exePath:   `C:\Program Files\Google\Chrome\Application\chrome.exe`,
			wantPkg:   "win.chrome.exe",
			wantLabel: "Google Chrome",
		},
		{
			exePath:   `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			wantPkg:   "win.msedge.exe",
			wantLabel: "Microsoft Edge",
		},
		{
			exePath:   `C:\Users\kid\AppData\Local\Roblox\Versions\version-1\RobloxPlayerBeta.exe`,
			wantPkg:   "win.robloxplayerbeta.exe",
			wantLabel: "Roblox",
		},
		{
			exePath:   `C:\Games\cool_game-client.exe`,
			wantPkg:   "win.cool_game-client.exe",
			wantLabel: "Cool Game Client",
		},
		{
			exePath:   "",
			wantPkg:   "",
			wantLabel: "",
		},
	}

	for _, tc := range tests {
		gotPkg, gotLabel := NormalizeApp(tc.exePath)
		if gotPkg != tc.wantPkg || gotLabel != tc.wantLabel {
			t.Errorf("NormalizeApp(%q) = (%q, %q), want (%q, %q)",
				tc.exePath, gotPkg, gotLabel, tc.wantPkg, tc.wantLabel)
		}
	}
}

func TestApplyEventAndJSONRoundtrip(t *testing.T) {
	const sid = "S-1-5-21-1001"
	const devID = "pc-win-kid"
	eng := tracker.NewEngine(map[string]string{sid: devID})

	t0 := int64(1_700_000_000_000)
	eng.SetScreenActive(sid, true, t0)

	rawEv := Event{
		Type:     "focus",
		TSMs:     t0,
		ExePath:  `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		PID:      4242,
		PipAppID: "win.vlc.exe",
		PipLabel: "VLC",
	}
	encoded, err := json.Marshal(rawEv)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded Event
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	if alert := ApplyEvent(sid, decoded, eng, t0); alert != "" {
		t.Fatalf("unexpected bypass alert for Chrome: %q", alert)
	}

	// Switch to WSL2 (triggers bypass alert and clears PiP).
	wslEv := Event{
		Type:    "focus",
		TSMs:    t0 + 10_000,
		ExePath: `C:\Windows\System32\wsl.exe`,
		PID:     5000,
	}
	if alert := ApplyEvent(sid, wslEv, eng, t0+10_000); alert != "win_bypass_wsl2:wsl.exe" {
		t.Fatalf("bypass alert = %q, want win_bypass_wsl2:wsl.exe", alert)
	}

	// Keepalive must not alter active foreground session.
	ApplyEvent(sid, Event{Type: "keepalive", TSMs: t0 + 15_000}, eng, t0+15_000)

	// Unmonitored SID must produce zero telemetry.
	ApplyEvent("S-1-5-21-9999", decoded, eng, t0+15_000)

	snap := eng.FlushAndChunk(devID, t0+20_000)
	if len(snap.AppSessions) != 3 {
		t.Fatalf("AppSessions len = %d, want 3 (screen_on + Chrome + wsl): %+v", len(snap.AppSessions), snap.AppSessions)
	}
	if len(snap.PipSessions) != 1 || snap.PipSessions[0].PipPackage != "win.vlc.exe" || snap.PipSessions[0].UnderPackage != "win.chrome.exe" || snap.PipSessions[0].Source != "accessibility" {
		t.Fatalf("unexpected PipSessions: %+v", snap.PipSessions)
	}
}

func TestApplyEventIdlePausesAndResumesScreen(t *testing.T) {
	const sid = "S-1-5-21-1001"
	const devID = "pc-win-kid"
	eng := tracker.NewEngine(map[string]string{sid: devID})

	t0 := int64(1_700_000_000_000)
	ApplyEvent(sid, Event{
		Type:    "focus",
		TSMs:    t0,
		ExePath: `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		IdleMs:  1000,
	}, eng, t0)

	// Crossing IdleThresholdMs closes screen_on and foreground.
	ApplyEvent(sid, Event{
		Type:   "focus",
		TSMs:   t0 + 60_000,
		IdleMs: IdleThresholdMs,
	}, eng, t0+60_000)

	snap := eng.FlushAndChunk(devID, t0+120_000)
	if len(snap.AppSessions) != 2 {
		t.Fatalf("expected 2 closed sessions (screen_on + Chrome) on idle, got %+v", snap.AppSessions)
	}
	for _, s := range snap.AppSessions {
		if s.EndMs != t0+60_000 {
			t.Fatalf("expected session to end at idle transition %d, got %d", t0+60_000, s.EndMs)
		}
	}
}
