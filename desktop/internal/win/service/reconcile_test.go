package service

import (
	"encoding/binary"
	"errors"
	"sync"
	"testing"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/uihelper"
)

func testMonitoredUsers() map[string]config.MonitoredUser {
	childA := config.MonitoredUser{
		Username:    "child-a",
		AccountID:   "S-1-5-21-1000-1001",
		DeviceID:    "win-child-a",
		DeviceLabel: "Family PC (child-a)",
	}
	childB := config.MonitoredUser{
		Username:    "child-b",
		AccountID:   "S-1-5-21-1000-1002",
		DeviceID:    "win-child-b",
		DeviceLabel: "Family PC (child-b)",
	}
	return map[string]config.MonitoredUser{
		childA.AccountID: childA,
		childB.AccountID: childB,
	}
}

func TestReconcileSessions_SessionIDReuseByUnmonitoredParent(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"
	parentSID := "S-1-5-21-1000-500"

	allowed := map[string]string{childSID: "win-child-a"}
	eng := tracker.NewEngine(allowed)

	// Step 1: Child logs into Session 2.
	step1 := reconcileSessions(nil, []liveSession{
		{SessionID: 2, SID: childSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsSessionLogon)

	if len(step1.StopSessionIDs) != 0 {
		t.Fatalf("expected no stopped sessions on initial logon, got %v", step1.StopSessionIDs)
	}
	if len(step1.StartSessions) != 1 || step1.StartSessions[0].SessionID != 2 || step1.StartSessions[0].AccountID != childSID {
		t.Fatalf("unexpected StartSessions: %+v", step1.StartSessions)
	}
	if len(step1.Transitions) != 1 || step1.Transitions[0].Kind != transitionLogon || step1.Transitions[0].User.AccountID != childSID {
		t.Fatalf("unexpected Transitions on logon: %+v", step1.Transitions)
	}
	eng.SetScreenActive(childSID, true, 1_000)
	eng.SetForeground(childSID, "win:chrome.exe", "Chrome", 1_000)

	// Step 2: Child logs off and unmonitored parent reuses Session 2.
	step2 := reconcileSessions(step1.NextSessions, []liveSession{
		{SessionID: 2, SID: parentSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsSessionLogon)

	if len(step2.StopSessionIDs) != 1 || step2.StopSessionIDs[0] != 2 {
		t.Fatalf("expected session 2 to stop on SID reuse, got %v", step2.StopSessionIDs)
	}
	if _, stillTracked := step2.NextSessions[2]; stillTracked {
		t.Fatalf("expected session 2 to be pruned from tracked sessions, got %+v", step2.NextSessions)
	}
	if step2.ActiveAccounts[childSID] {
		t.Fatalf("expected child account to be inactive after session reuse")
	}
	if len(step2.StartSessions) != 0 {
		t.Fatalf("expected no helpers started for unmonitored parent, got %+v", step2.StartSessions)
	}
	if len(step2.Transitions) != 1 || step2.Transitions[0].Kind != transitionLogoff || step2.Transitions[0].User.AccountID != childSID {
		t.Fatalf("expected logoff transition for child, got %+v", step2.Transitions)
	}

	// Applying the logoff transition ends the child's active screen session cleanly.
	eng.SetScreenActive(childSID, false, 61_000)
	snap := eng.FlushAndChunk("win-child-a", 121_000)
	if len(snap.AppSessions) != 2 {
		t.Fatalf("expected 2 sessions (screen_on and foreground) before reuse, got %+v", snap.AppSessions)
	}
	for _, s := range snap.AppSessions {
		if s.EndMs-s.StartMs != 60_000 {
			t.Fatalf("expected 60000ms duration for %s, got %d", s.PackageName, s.EndMs-s.StartMs)
		}
	}
	// Time passes while the parent uses Session 2. The child accumulates zero app sessions.
	snapAfter := eng.FlushAndChunk("win-child-a", 300_000)
	if len(snapAfter.AppSessions) != 0 {
		t.Fatalf("expected zero app sessions while parent uses reused session, got %+v", snapAfter.AppSessions)
	}
}

func TestReconcileSessions_SessionIDReuseBetweenMonitoredUsers(t *testing.T) {
	monitored := testMonitoredUsers()
	childASID := "S-1-5-21-1000-1001"
	childBSID := "S-1-5-21-1000-1002"

	prev := map[uint32]trackedSession{
		2: {SessionID: 2, AccountID: childASID, DeviceID: "win-child-a", Active: true, Locked: false},
	}

	res := reconcileSessions(prev, []liveSession{
		{SessionID: 2, SID: childBSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsSessionLogon)

	if len(res.StopSessionIDs) != 1 || res.StopSessionIDs[0] != 2 {
		t.Fatalf("expected old session 2 helper to stop, got %v", res.StopSessionIDs)
	}
	if len(res.StartSessions) != 1 || res.StartSessions[0].AccountID != childBSID {
		t.Fatalf("expected session 2 helper to start for child-b, got %+v", res.StartSessions)
	}
	if res.ActiveAccounts[childASID] {
		t.Fatalf("expected child-a inactive")
	}
	if !res.ActiveAccounts[childBSID] {
		t.Fatalf("expected child-b active")
	}
	if len(res.Transitions) != 2 {
		t.Fatalf("expected 2 transitions (logoff child-a, logon child-b), got %+v", res.Transitions)
	}
	if res.Transitions[0].Kind != transitionLogoff || res.Transitions[0].User.AccountID != childASID {
		t.Fatalf("unexpected first transition: %+v", res.Transitions[0])
	}
	if res.Transitions[1].Kind != transitionLogon || res.Transitions[1].User.AccountID != childBSID {
		t.Fatalf("unexpected second transition: %+v", res.Transitions[1])
	}
}

func TestReconcileSessions_LogonLockUnlockLogoffWithExplicitLockState(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"

	// Logon.
	r1 := reconcileSessions(nil, []liveSession{
		{SessionID: 3, SID: childSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsSessionLogon)
	if len(r1.Transitions) != 1 || r1.Transitions[0].Kind != transitionLogon {
		t.Fatalf("expected logon transition, got %+v", r1.Transitions)
	}

	// Lock reported via WTS lock state.
	r2 := reconcileSessions(r1.NextSessions, []liveSession{
		{SessionID: 3, SID: childSID, Active: true, LockState: lockStateLocked},
	}, monitored, wtsSessionLock)
	if len(r2.Transitions) != 1 || r2.Transitions[0].Kind != transitionLock {
		t.Fatalf("expected lock transition, got %+v", r2.Transitions)
	}
	if !r2.NextSessions[3].Locked {
		t.Fatalf("expected session 3 marked locked")
	}

	// Unlock reported via WTS lock state.
	r3 := reconcileSessions(r2.NextSessions, []liveSession{
		{SessionID: 3, SID: childSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsSessionUnlock)
	if len(r3.Transitions) != 1 || r3.Transitions[0].Kind != transitionUnlock {
		t.Fatalf("expected unlock transition, got %+v", r3.Transitions)
	}
	if r3.NextSessions[3].Locked {
		t.Fatalf("expected session 3 marked unlocked")
	}

	// Logoff removes the session from WTS.
	r4 := reconcileSessions(r3.NextSessions, nil, monitored, wtsSessionLogoff)
	if len(r4.StopSessionIDs) != 1 || r4.StopSessionIDs[0] != 3 {
		t.Fatalf("expected session 3 stopped on logoff, got %v", r4.StopSessionIDs)
	}
	if len(r4.Transitions) != 1 || r4.Transitions[0].Kind != transitionLogoff {
		t.Fatalf("expected logoff transition, got %+v", r4.Transitions)
	}
	if len(r4.NextSessions) != 0 {
		t.Fatalf("expected empty NextSessions after logoff, got %+v", r4.NextSessions)
	}
}

func TestReconcileSessions_LockUnlockFallbackWhenLockStateUnknown(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"

	r1 := reconcileSessions(nil, []liveSession{
		{SessionID: 4, SID: childSID, Active: true, LockState: lockStateUnknown},
	}, monitored, wtsSessionLogon)
	if len(r1.Transitions) != 1 || r1.Transitions[0].Kind != transitionLogon {
		t.Fatalf("expected logon transition, got %+v", r1.Transitions)
	}

	// Lock event with lockStateUnknown falls back to eventType.
	r2 := reconcileSessions(r1.NextSessions, []liveSession{
		{SessionID: 4, SID: childSID, Active: true, LockState: lockStateUnknown},
	}, monitored, wtsSessionLock)
	if len(r2.Transitions) != 1 || r2.Transitions[0].Kind != transitionLock {
		t.Fatalf("expected lock transition on fallback, got %+v", r2.Transitions)
	}

	// Periodic poll with lockStateUnknown preserves locked state without spurious unlock.
	r3 := reconcileSessions(r2.NextSessions, []liveSession{
		{SessionID: 4, SID: childSID, Active: true, LockState: lockStateUnknown},
	}, monitored, 0)
	if len(r3.Transitions) != 0 {
		t.Fatalf("expected no transition during periodic poll while locked, got %+v", r3.Transitions)
	}
	if !r3.NextSessions[4].Locked {
		t.Fatalf("expected locked state preserved across periodic poll")
	}

	// Unlock event restores unlocked state.
	r4 := reconcileSessions(r3.NextSessions, []liveSession{
		{SessionID: 4, SID: childSID, Active: true, LockState: lockStateUnknown},
	}, monitored, wtsSessionUnlock)
	if len(r4.Transitions) != 1 || r4.Transitions[0].Kind != transitionUnlock {
		t.Fatalf("expected unlock transition on fallback, got %+v", r4.Transitions)
	}
}

func TestReconcileSessions_FastUserSwitchingDisconnectAndReconnect(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"

	r1 := reconcileSessions(nil, []liveSession{
		{SessionID: 2, SID: childSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, 0)

	// Fast User Switching moves Session 2 to WTSDisconnected (Active=false).
	r2 := reconcileSessions(r1.NextSessions, []liveSession{
		{SessionID: 2, SID: childSID, Active: false, LockState: lockStateUnknown},
	}, monitored, wtsConsoleDisconnect)

	if !r2.ActiveAccounts[childSID] {
		t.Fatalf("expected child account to remain logged in during fast user switching")
	}
	if len(r2.StopSessionIDs) != 0 {
		t.Fatalf("expected no session stop during disconnect, got %v", r2.StopSessionIDs)
	}
	if len(r2.Transitions) != 1 || r2.Transitions[0].Kind != transitionLock {
		t.Fatalf("expected lock transition on disconnect, got %+v", r2.Transitions)
	}

	// User switches back to Session 2 (WTSActive).
	r3 := reconcileSessions(r2.NextSessions, []liveSession{
		{SessionID: 2, SID: childSID, Active: true, LockState: lockStateUnlocked},
	}, monitored, wtsConsoleConnect)

	if len(r3.Transitions) != 1 || r3.Transitions[0].Kind != transitionUnlock {
		t.Fatalf("expected unlock transition on reconnect, got %+v", r3.Transitions)
	}
	if len(r3.StartSessions) != 1 || r3.StartSessions[0].SessionID != 2 {
		t.Fatalf("expected session 2 in StartSessions on reconnect, got %+v", r3.StartSessions)
	}
}

func TestReconcileSessions_StartsHelpersForDisconnectedSessionAtStartup(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"

	res := reconcileSessions(nil, []liveSession{
		{SessionID: 2, SID: childSID, Active: false, LockState: lockStateUnknown},
	}, monitored, 0)

	if !res.ActiveAccounts[childSID] {
		t.Fatalf("expected disconnected session account to be active")
	}
	if len(res.StartSessions) != 1 || res.StartSessions[0].SessionID != 2 || res.StartSessions[0].AccountID != childSID {
		t.Fatalf("expected disconnected session 2 in StartSessions, got %+v", res.StartSessions)
	}
	if len(res.Transitions) != 1 || res.Transitions[0].Kind != transitionLogon {
		t.Fatalf("expected initial logon transition, got %+v", res.Transitions)
	}
}

func TestReconcileSessions_IgnoresSessionZeroAndEmptySID(t *testing.T) {
	monitored := testMonitoredUsers()
	res := reconcileSessions(nil, []liveSession{
		{SessionID: 0, SID: "S-1-5-18", Active: true, LockState: lockStateUnlocked},
		{SessionID: 5, SID: "", Active: true, LockState: lockStateUnlocked},
	}, monitored, 0)

	if len(res.NextSessions) != 0 || len(res.StartSessions) != 0 || len(res.Transitions) != 0 {
		t.Fatalf("expected empty result for session 0 and empty SID, got %+v", res)
	}
}

func TestVerifySessionSID(t *testing.T) {
	if err := verifySessionSID(2, "S-1-5-21-1000-1001", "S-1-5-21-1000-1001"); err != nil {
		t.Fatalf("expected matching SIDs to succeed, got %v", err)
	}

	err := verifySessionSID(2, "S-1-5-21-1000-1001", "S-1-5-21-1000-500")
	if err == nil {
		t.Fatalf("expected error on mismatched SIDs")
	}
	var mismatch *sessionSIDMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("expected sessionSIDMismatchError, got %T: %v", err, err)
	}
	if mismatch.sessionID != 2 || mismatch.expected != "S-1-5-21-1000-1001" || mismatch.actual != "S-1-5-21-1000-500" {
		t.Fatalf("unexpected mismatch fields: %+v", mismatch)
	}
}

func TestReconcileSessions_ConcurrentRaceSafe(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"
	parentSID := "S-1-5-21-1000-500"

	var mu sync.Mutex
	tracked := make(map[uint32]trackedSession)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				live := []liveSession{
					{SessionID: 2, SID: childSID, Active: true, LockState: lockStateUnlocked},
				}
				if (iter+j)%2 == 1 {
					live = []liveSession{
						{SessionID: 2, SID: parentSID, Active: true, LockState: lockStateUnlocked},
					}
				}
				mu.Lock()
				res := reconcileSessions(tracked, live, monitored, 0)
				tracked = res.NextSessions
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
}

func makeRawWTSInfoEx(level, sessionID, sessionState uint32, sessionFlags int32) []byte {
	// Mirror MSVC WTSINFOEXW layout:
	//   offset  0..3:  DWORD Level
	//   offset  4..7:  4 bytes of padding before 8-byte aligned WTSINFOEX_LEVEL_W
	//   offset  8..11: ULONG SessionId
	//   offset 12..15: WTS_CONNECTSTATE_CLASS SessionState
	//   offset 16..19: LONG SessionFlags
	buf := make([]byte, 32)
	binary.LittleEndian.PutUint32(buf[0:4], level)
	binary.LittleEndian.PutUint32(buf[8:12], sessionID)
	binary.LittleEndian.PutUint32(buf[12:16], sessionState)
	binary.LittleEndian.PutUint32(buf[16:20], uint32(sessionFlags))
	return buf
}

func TestParseWTSInfoExLockState(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want sessionLockState
	}{
		{
			// Active unlocked session has SessionState=0 (WTSActive) at offset 12 and
			// SessionFlags=1 (WTS_SESSIONSTATE_UNLOCK) at offset 16.
			name: "active unlocked session",
			raw:  makeRawWTSInfoEx(1, 1, 0, 1),
			want: lockStateUnlocked,
		},
		{
			name: "active locked session",
			raw:  makeRawWTSInfoEx(1, 1, 0, 0),
			want: lockStateLocked,
		},
		{
			name: "disconnected locked session",
			raw:  makeRawWTSInfoEx(1, 2, 4, 0),
			want: lockStateLocked,
		},
		{
			name: "disconnected unlocked session",
			raw:  makeRawWTSInfoEx(1, 2, 4, 1),
			want: lockStateUnlocked,
		},
		{
			name: "unknown flags -1",
			raw:  makeRawWTSInfoEx(1, 1, 0, -1),
			want: lockStateUnknown,
		},
		{
			name: "unknown flags 2",
			raw:  makeRawWTSInfoEx(1, 1, 0, 2),
			want: lockStateUnknown,
		},
		{
			name: "unsupported level 0",
			raw:  makeRawWTSInfoEx(0, 1, 0, 1),
			want: lockStateUnknown,
		},
		{
			name: "unsupported level 2",
			raw:  makeRawWTSInfoEx(2, 1, 0, 1),
			want: lockStateUnknown,
		},
		{
			name: "nil buffer",
			raw:  nil,
			want: lockStateUnknown,
		},
		{
			name: "truncated 16-byte buffer missing padded SessionFlags",
			raw:  makeRawWTSInfoEx(1, 1, 0, 1)[:16],
			want: lockStateUnknown,
		},
		{
			name: "truncated 19-byte buffer",
			raw:  makeRawWTSInfoEx(1, 1, 0, 1)[:19],
			want: lockStateUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseWTSInfoExLockState(tc.raw); got != tc.want {
				t.Fatalf("parseWTSInfoExLockState() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReconcileSessions_RawWTSInfoExActiveUnlockedRecordsUsage(t *testing.T) {
	monitored := testMonitoredUsers()
	childSID := "S-1-5-21-1000-1001"
	eng := tracker.NewEngine(map[string]string{childSID: "win-child-a"})

	// Simulate an active unlocked Windows 11 session (SessionState=WTSActive=0, SessionFlags=UNLOCK=1).
	raw := makeRawWTSInfoEx(1, 1, 0, 1)
	lockState := parseWTSInfoExLockState(raw)
	if lockState != lockStateUnlocked {
		t.Fatalf("parseWTSInfoExLockState = %v, want lockStateUnlocked", lockState)
	}

	res := reconcileSessions(nil, []liveSession{
		{SessionID: 1, SID: childSID, Active: true, LockState: lockState},
	}, monitored, 0)
	if res.NextSessions[1].Locked {
		t.Fatalf("expected active unlocked session to have Locked=false")
	}

	t0 := int64(1_760_000_000_000)
	eng.SetScreenActive(childSID, true, t0)
	uihelper.ApplyEvent(childSID, uihelper.Event{
		Type:    "focus",
		TSMs:    t0,
		ExePath: `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		IdleMs:  100,
	}, eng, t0)

	snap := eng.FlushAndChunk("win-child-a", t0+60_000)
	if len(snap.AppSessions) != 2 {
		t.Fatalf("expected screen_on and foreground sessions, got %+v", snap.AppSessions)
	}
}
