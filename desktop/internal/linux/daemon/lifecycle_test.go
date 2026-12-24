//go:build linux

package daemon

import "testing"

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
