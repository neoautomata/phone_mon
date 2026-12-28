package service

import (
	"encoding/binary"
	"fmt"
	"sort"

	"phone_mon/desktop/internal/config"
)

const (
	wtsConsoleConnect    = 1
	wtsConsoleDisconnect = 2
	wtsRemoteConnect     = 3
	wtsRemoteDisconnect  = 4
	wtsSessionLogon      = 5
	wtsSessionLogoff     = 6
	wtsSessionLock       = 7
	wtsSessionUnlock     = 8

	// WTSINFOEXW layout on Windows (MSVC default 8-byte alignment for LARGE_INTEGER
	// inside WTSINFOEX_LEVEL1_W):
	//   offset  0..3:  DWORD Level
	//   offset  4..7:  4 bytes of struct padding before WTSINFOEX_LEVEL_W union
	//   offset  8..11: ULONG SessionId
	//   offset 12..15: WTS_CONNECTSTATE_CLASS SessionState
	//   offset 16..19: LONG SessionFlags
	wtsInfoExMinBytes     = 20
	wtsSessionStateLock   = 0
	wtsSessionStateUnlock = 1
)

type sessionLockState int

const (
	lockStateUnknown sessionLockState = iota
	lockStateLocked
	lockStateUnlocked
)

// parseWTSInfoExLockState extracts the session lock state from a raw Win32 WTSINFOEXW buffer.
func parseWTSInfoExLockState(raw []byte) sessionLockState {
	if len(raw) < wtsInfoExMinBytes {
		return lockStateUnknown
	}
	level := binary.LittleEndian.Uint32(raw[0:4])
	if level != 1 {
		return lockStateUnknown
	}
	sessionFlags := int32(binary.LittleEndian.Uint32(raw[16:20]))
	switch sessionFlags {
	case wtsSessionStateLock:
		return lockStateLocked
	case wtsSessionStateUnlock:
		return lockStateUnlocked
	default:
		return lockStateUnknown
	}
}

type liveSession struct {
	SessionID uint32
	SID       string
	Active    bool
	LockState sessionLockState
}

type trackedSession struct {
	SessionID uint32
	AccountID string
	DeviceID  string
	Active    bool
	Locked    bool
}

type sessionTransitionKind int

const (
	transitionLogon sessionTransitionKind = iota
	transitionLogoff
	transitionLock
	transitionUnlock
)

type sessionTransition struct {
	Kind sessionTransitionKind
	User config.MonitoredUser
}

type reconcileResult struct {
	NextSessions   map[uint32]trackedSession
	ActiveAccounts map[string]bool
	StopSessionIDs []uint32
	StartSessions  []trackedSession
	Transitions    []sessionTransition
}

type sessionSIDMismatchError struct {
	sessionID uint32
	expected  string
	actual    string
}

func (e *sessionSIDMismatchError) Error() string {
	return fmt.Sprintf("session %d user SID %q does not match expected %q", e.sessionID, e.actual, e.expected)
}

func verifySessionSID(sessionID uint32, expectedSID, actualSID string) error {
	if actualSID != expectedSID {
		return &sessionSIDMismatchError{
			sessionID: sessionID,
			expected:  expectedSID,
			actual:    actualSID,
		}
	}
	return nil
}

// reconcileSessions compares the previous tracked session map against the live WTS
// snapshot and returns the updated state, helper stop/start actions, and account transitions.
func reconcileSessions(
	prev map[uint32]trackedSession,
	live []liveSession,
	monitored map[string]config.MonitoredUser,
	eventType uint32,
) reconcileResult {
	liveByID := make(map[uint32]liveSession, len(live))
	for _, ls := range live {
		if ls.SessionID == 0 {
			continue
		}
		liveByID[ls.SessionID] = ls
	}

	var stopIDs []uint32
	for sessID, prevSess := range prev {
		ls, exists := liveByID[sessID]
		_, stillMonitored := monitored[prevSess.AccountID]
		if !exists || !stillMonitored || ls.SID == "" || ls.SID != prevSess.AccountID {
			stopIDs = append(stopIDs, sessID)
		}
	}
	sort.Slice(stopIDs, func(i, j int) bool { return stopIDs[i] < stopIDs[j] })

	next := make(map[uint32]trackedSession)
	var startSessions []trackedSession
	for _, ls := range live {
		if ls.SessionID == 0 || ls.SID == "" {
			continue
		}
		u, ok := monitored[ls.SID]
		if !ok {
			continue
		}

		locked := false
		switch ls.LockState {
		case lockStateLocked:
			locked = true
		case lockStateUnlocked:
			locked = false
		default:
			if prevSess, hadPrev := prev[ls.SessionID]; hadPrev && prevSess.AccountID == ls.SID {
				locked = prevSess.Locked
			}
			switch eventType {
			case wtsSessionLock, wtsConsoleDisconnect, wtsRemoteDisconnect:
				if ls.Active {
					locked = true
				}
			case wtsSessionUnlock, wtsConsoleConnect, wtsRemoteConnect:
				if ls.Active {
					locked = false
				}
			}
		}

		ts := trackedSession{
			SessionID: ls.SessionID,
			AccountID: u.AccountID,
			DeviceID:  u.DeviceID,
			Active:    ls.Active,
			Locked:    locked,
		}
		next[ls.SessionID] = ts
		startSessions = append(startSessions, ts)
	}
	sort.Slice(startSessions, func(i, j int) bool { return startSessions[i].SessionID < startSessions[j].SessionID })

	prevLoggedIn := make(map[string]bool)
	prevScreenEligible := make(map[string]bool)
	for _, ts := range prev {
		prevLoggedIn[ts.AccountID] = true
		if ts.Active && !ts.Locked {
			prevScreenEligible[ts.AccountID] = true
		}
	}

	nextLoggedIn := make(map[string]bool)
	nextScreenEligible := make(map[string]bool)
	for _, ts := range next {
		nextLoggedIn[ts.AccountID] = true
		if ts.Active && !ts.Locked {
			nextScreenEligible[ts.AccountID] = true
		}
	}

	accountIDs := make([]string, 0, len(monitored))
	for acct := range monitored {
		accountIDs = append(accountIDs, acct)
	}
	sort.Strings(accountIDs)

	activeAccounts := make(map[string]bool, len(monitored))
	var transitions []sessionTransition
	for _, acct := range accountIDs {
		u := monitored[acct]
		wasIn := prevLoggedIn[acct]
		nowIn := nextLoggedIn[acct]
		wasScreen := prevScreenEligible[acct]
		nowScreen := nextScreenEligible[acct]

		activeAccounts[acct] = nowIn

		switch {
		case wasIn && !nowIn:
			transitions = append(transitions, sessionTransition{Kind: transitionLogoff, User: u})
		case !wasIn && nowIn:
			transitions = append(transitions, sessionTransition{Kind: transitionLogon, User: u})
		case wasIn && nowIn && wasScreen && !nowScreen:
			transitions = append(transitions, sessionTransition{Kind: transitionLock, User: u})
		case wasIn && nowIn && !wasScreen && nowScreen:
			transitions = append(transitions, sessionTransition{Kind: transitionUnlock, User: u})
		}
	}

	return reconcileResult{
		NextSessions:   next,
		ActiveAccounts: activeAccounts,
		StopSessionIDs: stopIDs,
		StartSessions:  startSessions,
		Transitions:    transitions,
	}
}
