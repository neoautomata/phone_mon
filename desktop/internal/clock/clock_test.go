package clock

import (
	"strings"
	"testing"
)

func TestCheckJump(t *testing.T) {
	const baseWall int64 = 1700000000000
	const baseBoot int64 = 60_000
	const minMs int64 = 60_000

	tests := []struct {
		name       string
		prev       Baseline
		nowWall    int64
		nowBoot    int64
		nowBootID  string
		wantPrefix string
	}{
		{
			name:      "initial baseline produces no alert",
			prev:      Baseline{},
			nowWall:   baseWall,
			nowBoot:   baseBoot,
			nowBootID: "boot-1",
		},
		{
			name:      "normal elapsed time including sleep produces no alert",
			prev:      Baseline{WallMs: baseWall, BootMs: baseBoot, BootID: "boot-1"},
			nowWall:   baseWall + 8*60*minMs,
			nowBoot:   baseBoot + 8*60*minMs,
			nowBootID: "boot-1",
		},
		{
			name:       "runtime forward jump beyond 5m flags alert",
			prev:       Baseline{WallMs: baseWall, BootMs: baseBoot, BootID: "boot-1"},
			nowWall:    baseWall + 20*minMs,
			nowBoot:    baseBoot + 1*minMs,
			nowBootID:  "boot-1",
			wantPrefix: "clock_jump_forward:",
		},
		{
			name:       "runtime backward jump (or NTP correcting forward BIOS edit) flags alert",
			prev:       Baseline{WallMs: baseWall, BootMs: baseBoot, BootID: "boot-1"},
			nowWall:    baseWall - 30*minMs,
			nowBoot:    baseBoot + 1*minMs,
			nowBootID:  "boot-1",
			wantPrefix: "clock_jump_backward:",
		},
		{
			name:       "reboot with backward BIOS clock edit flags bios_clock_jump_backward",
			prev:       Baseline{WallMs: baseWall, BootMs: baseBoot, BootID: "boot-1"},
			nowWall:    baseWall - 60*minMs,
			nowBoot:    5_000,
			nowBootID:  "boot-2",
			wantPrefix: "bios_clock_jump_backward:",
		},
		{
			name:      "reboot with normal forward elapsed time produces no alert",
			prev:      Baseline{WallMs: baseWall, BootMs: baseBoot, BootID: "boot-1"},
			nowWall:   baseWall + 10*minMs,
			nowBoot:   5_000,
			nowBootID: "boot-2",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := CheckJump(tc.prev, tc.nowWall, tc.nowBoot, tc.nowBootID, DefaultThresholdMs)
			if tc.wantPrefix == "" {
				if len(res.Alerts) != 0 {
					t.Fatalf("Alerts = %v, want none", res.Alerts)
				}
				return
			}
			if len(res.Alerts) != 1 || !strings.HasPrefix(res.Alerts[0], tc.wantPrefix) {
				t.Fatalf("Alerts = %v, want prefix %q", res.Alerts, tc.wantPrefix)
			}
		})
	}
}

func TestCheckServerDrift(t *testing.T) {
	const srv int64 = 1700000000000
	const minMs int64 = 60_000

	if alert, ok := CheckServerDrift(srv+4*minMs, srv, DefaultThresholdMs); ok {
		t.Fatalf("unexpected alert within 5m: %q", alert)
	}
	if alert, ok := CheckServerDrift(srv+60*minMs, srv, DefaultThresholdMs); !ok || !strings.HasPrefix(alert, "bios_clock_ahead_server:") {
		t.Fatalf("got (%q, %v), want bios_clock_ahead_server", alert, ok)
	}
	if alert, ok := CheckServerDrift(srv-60*minMs, srv, DefaultThresholdMs); !ok || !strings.HasPrefix(alert, "bios_clock_behind_server:") {
		t.Fatalf("got (%q, %v), want bios_clock_behind_server", alert, ok)
	}
}
