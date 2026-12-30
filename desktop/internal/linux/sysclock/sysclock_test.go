//go:build linux

package sysclock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLinuxClockReadsBootTimeAndBootID(t *testing.T) {
	var c Clock
	if c.WallNowMs() <= 0 {
		t.Fatalf("WallNowMs() must be positive")
	}
	if c.BootNowMs() <= 0 {
		t.Fatalf("BootNowMs() must be positive")
	}
	if c.MonotonicNowMs() <= 0 {
		t.Fatalf("MonotonicNowMs() must be positive")
	}
	if c.BootID() == "" {
		t.Fatalf("BootID() must not be empty on Linux")
	}
}

func TestWatchClockSetExitsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan error, 1)
	go func() {
		done <- WatchClockSet(ctx, nil)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WatchClockSet returned %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("WatchClockSet did not exit promptly on canceled context")
	}
}
