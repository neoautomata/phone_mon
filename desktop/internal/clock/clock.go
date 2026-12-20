// Package clock detects wall-clock jumps, BIOS/RTC clock edits, and server time drift.
package clock

import (
	"fmt"
)

// DefaultThresholdMs is the 5-minute clock jump and drift threshold matching phonemon-server.
const DefaultThresholdMs int64 = 5 * 60 * 1000

// Baseline stores the last observed wall clock, boot clock, and boot identifier.
type Baseline struct {
	WallMs int64  `json:"wall_ms"`
	BootMs int64  `json:"boot_ms"`
	BootID string `json:"boot_id"`
}

// CheckResult describes the outcome of comparing current clocks against a baseline.
type CheckResult struct {
	UpdatedBaseline Baseline
	Alerts          []string
}

// CheckJump compares current wall time, boot time (which advances during sleep and hibernate),
// and boot ID against prev. It flags both runtime wall-clock jumps and backward BIOS/RTC
// clock edits across reboots.
func CheckJump(prev Baseline, nowWallMs, nowBootMs int64, nowBootID string, thresholdMs int64) CheckResult {
	if thresholdMs <= 0 {
		thresholdMs = DefaultThresholdMs
	}
	next := Baseline{
		WallMs: nowWallMs,
		BootMs: nowBootMs,
		BootID: nowBootID,
	}
	if prev.WallMs <= 0 {
		return CheckResult{UpdatedBaseline: next}
	}

	var alerts []string
	sameBoot := prev.BootID != "" && nowBootID != "" && prev.BootID == nowBootID
	if !sameBoot {
		// Reboot or boot-ID change: detect backward BIOS/RTC clock edits.
		// Forward BIOS edits are detected on next NTP correction or server /ping check.
		deltaMs := nowWallMs - prev.WallMs
		if deltaMs < -thresholdMs {
			alerts = append(alerts, fmt.Sprintf("bios_clock_jump_backward:%ds", deltaMs/1000))
		}
		return CheckResult{UpdatedBaseline: next, Alerts: alerts}
	}

	// Same boot: compare elapsed wall time against elapsed boot clock (CLOCK_BOOTTIME / GetTickCount64).
	deltaWall := nowWallMs - prev.WallMs
	deltaBoot := nowBootMs - prev.BootMs
	if deltaBoot < 0 {
		// Defensive guard against unexpected monotonic reset.
		if deltaWall < -thresholdMs {
			alerts = append(alerts, fmt.Sprintf("clock_jump_backward:%ds", deltaWall/1000))
		}
		return CheckResult{UpdatedBaseline: next, Alerts: alerts}
	}
	driftMs := deltaWall - deltaBoot
	if driftMs > thresholdMs {
		alerts = append(alerts, fmt.Sprintf("clock_jump_forward:%ds", driftMs/1000))
	} else if driftMs < -thresholdMs {
		alerts = append(alerts, fmt.Sprintf("clock_jump_backward:%ds", driftMs/1000))
	}
	return CheckResult{UpdatedBaseline: next, Alerts: alerts}
}

// CheckServerDrift compares local wall time against authoritative server time.
// It catches both forward and backward BIOS/RTC edits as soon as the host contacts the server.
func CheckServerDrift(localWallMs, serverTimeMs, thresholdMs int64) (string, bool) {
	if thresholdMs <= 0 {
		thresholdMs = DefaultThresholdMs
	}
	if localWallMs <= 0 || serverTimeMs <= 0 {
		return "", false
	}
	driftMs := localWallMs - serverTimeMs
	if driftMs > thresholdMs {
		return fmt.Sprintf("bios_clock_ahead_server:+%ds", driftMs/1000), true
	}
	if driftMs < -thresholdMs {
		return fmt.Sprintf("bios_clock_behind_server:%ds", driftMs/1000), true
	}
	return "", false
}
