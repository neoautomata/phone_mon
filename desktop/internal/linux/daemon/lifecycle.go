//go:build linux

package daemon

import (
	"bufio"
	"context"
	"os/exec"
	"strings"
	"time"
)

// parseLogindSignalLine parses gdbus monitor lines for systemd-logind Manager signals.
func parseLogindSignalLine(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if strings.Contains(trimmed, "PrepareForSleep") {
		if strings.Contains(trimmed, "(true,)") || strings.Contains(trimmed, "(true)") {
			return "sleep", true
		}
		if strings.Contains(trimmed, "(false,)") || strings.Contains(trimmed, "(false)") {
			return "wake", true
		}
		return "", false
	}
	if strings.Contains(trimmed, "PrepareForShutdown") {
		if strings.Contains(trimmed, "(true,)") || strings.Contains(trimmed, "(true)") {
			return "shutdown", true
		}
		return "", false
	}
	return "", false
}

// aggregateSessionState summarizes per-UID presence and lock state across all active logind sessions.
func aggregateSessionState(sessions []activeSession, isMonitored func(uid string) bool) (map[string]bool, map[string]bool) {
	active := make(map[string]bool)
	unlocked := make(map[string]bool)
	for _, sess := range sessions {
		if !isMonitored(sess.UID) {
			continue
		}
		active[sess.UID] = true
		if sess.Active && !sess.Locked {
			unlocked[sess.UID] = true
		}
	}
	locked := make(map[string]bool, len(active))
	for uid := range active {
		locked[uid] = !unlocked[uid]
	}
	return active, locked
}

// evaluateSessionTransitions detects login, logout, lock, and unlock events between two polls.
func evaluateSessionTransitions(prevActive, prevLocked, nowActive, nowLocked map[string]bool) map[string]string {
	events := make(map[string]string)
	for uid, isNowActive := range nowActive {
		if !isNowActive {
			continue
		}
		if !prevActive[uid] {
			events[uid] = "user_login"
			continue
		}
		wasLocked := prevLocked[uid]
		isNowLocked := nowLocked[uid]
		if !wasLocked && isNowLocked {
			events[uid] = "lock"
		} else if wasLocked && !isNowLocked {
			events[uid] = "unlock"
		}
	}
	for uid, wasActive := range prevActive {
		if wasActive && !nowActive[uid] {
			events[uid] = "user_logout"
		}
	}
	return events
}

// watchLogindPowerEvents monitors systemd-logind PrepareForSleep and PrepareForShutdown D-Bus signals.
func watchLogindPowerEvents(ctx context.Context, onEvent func(event string)) {
	if _, err := exec.LookPath("gdbus"); err != nil {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		runLogindMonitorOnce(ctx, onEvent)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func runLogindMonitorOnce(ctx context.Context, onEvent func(event string)) {
	cmd := exec.CommandContext(
		ctx,
		"gdbus", "monitor", "--system",
		"--dest", "org.freedesktop.login1",
		"--object-path", "/org/freedesktop/login1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		if ev, ok := parseLogindSignalLine(sc.Text()); ok {
			onEvent(ev)
		}
	}
	// Reap the gdbus child process after stdout closes or context cancels.
	_ = cmd.Wait()
}
