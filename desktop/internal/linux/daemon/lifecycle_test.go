//go:build linux

package daemon

import (
	"os"
	"testing"

	"phone_mon/desktop/internal/tracker"
)

func TestParseLogindSignalLine(t *testing.T) {
	cases := []struct {
		line   string
		wantEv string
		wantOK bool
	}{
		{"/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForSleep (true,)", "sleep", true},
		{"/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForSleep (false,)", "wake", true},
		{"/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForShutdown (true,)", "shutdown", true},
		{"/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForShutdown (false,)", "", false},
		{"/org/freedesktop/login1: org.freedesktop.login1.Manager.SessionNew ('3', objectpath '/org/freedesktop/login1/session/_33')", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := parseLogindSignalLine(tc.line)
		if got != tc.wantEv || ok != tc.wantOK {
			t.Errorf("parseLogindSignalLine(%q) = (%q, %v), want (%q, %v)", tc.line, got, ok, tc.wantEv, tc.wantOK)
		}
	}
}

func TestAggregateAndEvaluateSessionTransitions(t *testing.T) {
	monitored := func(uid string) bool { return uid == "1001" || uid == "1002" }

	// Poll 1: user 1001 logs in unlocked, unmonitored 1000 ignored.
	a1, l1 := aggregateSessionState([]activeSession{
		{UID: "1000", Active: true, Locked: false},
		{UID: "1001", Active: true, Locked: false},
	}, monitored)
	tr1 := evaluateSessionTransitions(map[string]bool{}, map[string]bool{}, a1, l1)
	if tr1["1001"] != "user_login" || len(tr1) != 1 {
		t.Fatalf("poll 1 transitions = %v, want {1001: user_login}", tr1)
	}

	// Poll 2: user 1001 locks screen.
	a2, l2 := aggregateSessionState([]activeSession{
		{UID: "1001", Active: true, Locked: true},
	}, monitored)
	tr2 := evaluateSessionTransitions(a1, l1, a2, l2)
	if tr2["1001"] != "lock" || len(tr2) != 1 {
		t.Fatalf("poll 2 transitions = %v, want {1001: lock}", tr2)
	}

	// Poll 3: user 1001 stays locked -> no transition.
	tr3 := evaluateSessionTransitions(a2, l2, a2, l2)
	if len(tr3) != 0 {
		t.Fatalf("poll 3 transitions = %v, want empty", tr3)
	}

	// Poll 4: user 1001 unlocks screen and user 1002 logs in locked.
	a4, l4 := aggregateSessionState([]activeSession{
		{UID: "1001", Active: true, Locked: false},
		{UID: "1002", Active: false, Locked: true},
	}, monitored)
	tr4 := evaluateSessionTransitions(a2, l2, a4, l4)
	if tr4["1001"] != "unlock" || tr4["1002"] != "user_login" || len(tr4) != 2 {
		t.Fatalf("poll 4 transitions = %v, want {1001: unlock, 1002: user_login}", tr4)
	}

	// Poll 5: user 1001 logs out.
	a5, l5 := aggregateSessionState([]activeSession{
		{UID: "1002", Active: false, Locked: true},
	}, monitored)
	tr5 := evaluateSessionTransitions(a4, l4, a5, l5)
	if tr5["1001"] != "user_logout" || len(tr5) != 1 {
		t.Fatalf("poll 5 transitions = %v, want {1001: user_logout}", tr5)
	}
}

func TestAggregateUserSessionsMultiSessionKeepsScreenActive(t *testing.T) {
	const uid = "1001"
	monitored := func(u string) bool { return u == uid }

	sessions := []activeSession{
		{SessionID: "1", UID: uid, Type: "wayland", Active: true, Locked: false, LeaderPID: 1200},
		{SessionID: "2", UID: uid, Type: "tty", Active: false, Locked: false, LeaderPID: 1300},
		{SessionID: "3", UID: uid, Type: "unspecified", Active: false, Locked: true, LeaderPID: 1400},
		{SessionID: "4", UID: "1000", Type: "wayland", Active: true, Locked: false, LeaderPID: 1500},
	}

	aggMap := aggregateUserSessions(sessions, monitored)
	if len(aggMap) != 1 {
		t.Fatalf("expected 1 monitored UID in aggregate, got %d", len(aggMap))
	}
	agg := aggMap[uid]
	if !agg.AnyActive || !agg.AnyUnlocked || !agg.HasGraphical || !agg.HasActiveGraphical {
		t.Fatalf("unexpected aggregate flags: %+v", agg)
	}
	if len(agg.GraphicalPIDs) != 1 || agg.GraphicalPIDs[0] != 1200 {
		t.Fatalf("GraphicalPIDs = %v, want [1200]", agg.GraphicalPIDs)
	}

	// Verify tracker.Engine keeps screen-active, foreground, PiP, and hotspot open across the poll.
	eng := tracker.NewEngine(map[string]string{uid: "pc-child"})
	eng.SetScreenActive(uid, true, 1000)
	eng.SetForeground(uid, "org.mozilla.firefox", "Firefox", 1000)
	eng.SetPip(uid, "org.mozilla.firefox", "Firefox", "", "", "accessibility", 1000)
	eng.SetHotspot(uid, true, "usb_tether:usb0", 1000)

	// Apply aggregated session state at t=6000 (simulating a 5s poll).
	screenActive := agg.AnyUnlocked
	eng.SetScreenActive(uid, screenActive, 6000)
	eng.SetHotspot(uid, agg.AnyUnlocked, "usb_tether:usb0", 6000)

	snap := eng.FlushAndChunk("pc-child", 11000)
	var sawScreenOn, sawForeground bool
	for _, s := range snap.AppSessions {
		if s.Category == "screen_on" && s.StartMs == 1000 && s.EndMs == 11000 {
			sawScreenOn = true
		}
		if s.Category == "foreground" && s.PackageName == "org.mozilla.firefox" && s.StartMs == 1000 && s.EndMs == 11000 {
			sawForeground = true
		}
	}
	if !sawScreenOn || !sawForeground || len(snap.AppSessions) != 2 {
		t.Fatalf("expected unbroken screen_on and foreground sessions [1000,11000], got %+v", snap.AppSessions)
	}
	if len(snap.PipSessions) != 1 || snap.PipSessions[0].StartMs != 1000 || snap.PipSessions[0].EndMs != 11000 {
		t.Fatalf("expected unbroken PiP session [1000,11000], got %+v", snap.PipSessions)
	}
	if len(snap.HotspotSessions) != 1 || snap.HotspotSessions[0].StartMs != 1000 || snap.HotspotSessions[0].EndMs != 11000 {
		t.Fatalf("expected unbroken hotspot session [1000,11000], got %+v", snap.HotspotSessions)
	}
}

func TestAlertQueueDeduplicatesAndCaps(t *testing.T) {
	q := newAlertQueue(3)
	q.Add("dev-1", "linux_vpn_bypass:wg0")
	q.Add("dev-1", "linux_vpn_bypass:wg0")
	q.Add("dev-1", "linux_helper_stalled:uid=1001")
	q.Add("dev-1", "linux_nested_compositor:gamescope")
	q.Add("dev-1", "linux_fourth_alert_over_cap")
	q.Add("dev-1", "")

	got := q.Drain("dev-1")
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated capped alerts, got %v", got)
	}
	if got[0] != "linux_vpn_bypass:wg0" || got[1] != "linux_helper_stalled:uid=1001" || got[2] != "linux_nested_compositor:gamescope" {
		t.Fatalf("unexpected alert order/contents: %v", got)
	}
	if after := q.Drain("dev-1"); len(after) != 0 {
		t.Fatalf("expected empty alerts after Drain, got %v", after)
	}
}

func TestResolvePIDInRootRejectsCrossUserPID(t *testing.T) {
	myPID := os.Getpid()
	myUID := uint32(os.Getuid())

	// Same UID resolves ExecutablePath from /proc/<pid>/exe.
	same := resolvePIDInRoot(myPID, myUID, "fallback.app", "")
	if same.ExecutablePath == "" {
		t.Fatalf("expected ExecutablePath for same-UID PID %d", myPID)
	}

	// Mismatched UID must skip /proc reads and fall back to appID.
	cross := resolvePIDInRoot(myPID, myUID+1, "fallback.app", "")
	if cross.ExecutablePath != "" {
		t.Fatalf("expected empty ExecutablePath for cross-UID PID, got %q", cross.ExecutablePath)
	}
	if cross.PackageName != "fallback.app" {
		t.Fatalf("expected fallback package name, got %q", cross.PackageName)
	}
}
