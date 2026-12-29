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

	deadline := time.Now().Add(200 * time.Millisecond)
	b2 := b1
	for time.Now().Before(deadline) {
		b2 = clk.BootNowMs()
		if b2 > b1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if b2 <= b1 {
		t.Fatalf("BootNowMs() did not advance: %d -> %d", b1, b2)
	}
}
