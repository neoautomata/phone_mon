//go:build windows

package sysclock

import (
	"strings"
	"testing"
	"time"
)

func TestWindowsClockMonotonicAndBootID(t *testing.T) {
	clk := New()
	if !strings.HasPrefix(clk.BootID(), "win-boot-") {
		t.Fatalf("BootID() = %q, want win-boot- prefix", clk.BootID())
	}

	w1 := clk.WallNowMs()
	b1 := clk.BootNowMs()
	if w1 <= 0 {
		t.Fatalf("WallNowMs() = %d, want > 0", w1)
	}
	if b1 < 0 {
		t.Fatalf("BootNowMs() = %d, want >= 0", b1)
	}

	time.Sleep(50 * time.Millisecond)

	b2 := clk.BootNowMs()
	if b2 < b1 {
		t.Fatalf("BootNowMs() moved backward: %d -> %d", b1, b2)
	}
}
