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

	// Verify WTS helpers handle both real Windows and compatibility layers cleanly.
	_ = querySessionLockState(0)
	_, _ = enumerateLiveSessions()
}
