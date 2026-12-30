//go:build windows

package service

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestCreateKillOnCloseJobAndWTSQueriesDoNotPanic(t *testing.T) {
	job, err := createKillOnCloseJob()
	if err != nil {
		t.Fatalf("createKillOnCloseJob: %v", err)
	}
	if err := windows.CloseHandle(job); err != nil {
		t.Fatalf("CloseHandle(job): %v", err)
	}

	lockState := querySessionLockState(0)
	if lockState != lockStateUnknown && lockState != lockStateLocked && lockState != lockStateUnlocked {
		t.Fatalf("querySessionLockState(0) returned invalid state %v", lockState)
	}

	sessions, ok := enumerateLiveSessions()
	if ok {
		for _, sess := range sessions {
			if sess.SessionID == 0 {
				t.Fatalf("enumerateLiveSessions() included session 0: %+v", sess)
			}
			if sess.SID == "" {
				t.Fatalf("enumerateLiveSessions() included empty SID: %+v", sess)
			}
		}
	}
}
