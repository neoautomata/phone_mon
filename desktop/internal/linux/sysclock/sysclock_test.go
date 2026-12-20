//go:build linux

package sysclock

import (
	"testing"
)

func TestLinuxClockReadsBootTimeAndBootID(t *testing.T) {
	var c Clock
	if c.WallNowMs() <= 0 {
		t.Fatalf("WallNowMs() must be positive")
	}
	if c.BootNowMs() <= 0 {
		t.Fatalf("BootNowMs() must be positive")
	}
	if c.BootID() == "" {
		t.Fatalf("BootID() must not be empty on Linux")
	}
}
