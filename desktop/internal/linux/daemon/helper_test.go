//go:build linux

package daemon

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/linux/ipc"
	"phone_mon/desktop/internal/tracker"
)

func TestTruncateUTF8AndSanitizeHelperEvent(t *testing.T) {
	// Multi-byte UTF-8 truncation must never split a rune.
	s := strings.Repeat("é", 300) // 600 bytes
	got := truncateUTF8(s, helperMaxFieldBytes)
	if len(got) > helperMaxFieldBytes {
		t.Fatalf("len(got) = %d, want <= %d", len(got), helperMaxFieldBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated string is not valid UTF-8")
	}

	ev := sanitizeHelperEvent(ipc.HelperEvent{
		Type:        "media",
		AppID:       strings.Repeat("a", 800),
		WMClass:     strings.Repeat("b", 800),
		MediaTitle:  strings.Repeat("c", 800),
		MediaArtist: strings.Repeat("d", 800),
	})
	if len(ev.AppID) != helperMaxFieldBytes || len(ev.WMClass) != helperMaxFieldBytes ||
		len(ev.MediaTitle) != helperMaxFieldBytes || len(ev.MediaArtist) != helperMaxFieldBytes {
		t.Fatalf("expected all fields capped at %d bytes, got %d/%d/%d/%d",
			helperMaxFieldBytes, len(ev.AppID), len(ev.WMClass), len(ev.MediaTitle), len(ev.MediaArtist))
	}
}

func TestServeBridgeSocketBoundsOversizedLinesAndFields(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "phonemon-bridge.sock")
	evCh := make(chan ipc.HelperEvent, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveBridgeSocket(ctx, sockPath, func(ev ipc.HelperEvent) {
			evCh <- ev
		})
	}()

	dial := func() net.Conn {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			c, err := net.DialTimeout("unix", sockPath, 200*time.Millisecond)
			if err == nil {
				return c
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out dialing bridge socket %s", sockPath)
		return nil
	}

	// 1. Send an oversized line (> 16 KiB) to verify the server does not crash or stall.
	c1 := dial()
	oversized := `{"app_id":"` + strings.Repeat("x", bridgeMaxLineBytes+4096) + `"}` + "\n"
	if _, err := c1.Write([]byte(oversized)); err != nil {
		t.Fatalf("write oversized payload: %v", err)
	}
	if err := c1.Close(); err != nil {
		t.Fatalf("close oversized conn: %v", err)
	}

	// 2. Send a valid line with an over-length AppID (> 512 bytes) and verify truncation.
	c2 := dial()
	payload, err := json.Marshal(ipc.HelperEvent{
		AppID:      strings.Repeat("k", 1024),
		WMClass:    strings.Repeat("w", 1024),
		MediaTitle: strings.Repeat("m", 1024),
		PID:        777,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if _, err := c2.Write(append(payload, '\n')); err != nil {
		t.Fatalf("write valid payload: %v", err)
	}
	if err := c2.Close(); err != nil {
		t.Fatalf("close valid conn: %v", err)
	}

	select {
	case ev := <-evCh:
		if ev.Type != "focus" {
			t.Fatalf("expected focus type, got %q", ev.Type)
		}
		if ev.Bridge != "gnome-shell" {
			t.Fatalf("expected bridge gnome-shell, got %q", ev.Bridge)
		}
		if ev.PID != 777 {
			t.Fatalf("expected PID 777, got %d", ev.PID)
		}
		if len(ev.AppID) != helperMaxFieldBytes || len(ev.WMClass) != helperMaxFieldBytes {
			t.Fatalf("expected truncated fields (%d), got %d/%d",
				helperMaxFieldBytes, len(ev.AppID), len(ev.WMClass))
		}
		if ev.MediaTitle != "" {
			t.Fatalf("expected non-focus field MediaTitle to be dropped, got %q", ev.MediaTitle)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for focus event after oversized line")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("serveBridgeSocket did not stop on context cancel")
	}
}

func TestServeBridgeSocketRejectsForgedEventTypes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "phonemon-bridge.sock")
	evCh := make(chan ipc.HelperEvent, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveBridgeSocket(ctx, sockPath, func(ev ipc.HelperEvent) {
			evCh <- ev
		})
	}()

	var conn net.Conn
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		conn, err = net.DialTimeout("unix", sockPath, 200*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if conn == nil {
		t.Fatalf("timed out dialing bridge socket %s", sockPath)
	}

	forged := []ipc.HelperEvent{
		{Type: "idle", IdleMs: 999999, AppID: "forged-idle"},
		{Type: "bridge_status", Bridge: "pipewire", WindowOK: true, MediaOK: true, AppID: "forged-status"},
		{Type: "media", PID: 42, AppID: "spotify", Playing: true, AudioOutput: "speaker", MediaTitle: "Track", MediaArtist: "Artist"},
	}
	for _, msg := range forged {
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal forged message: %v", err)
		}
		if _, err := conn.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write forged message: %v", err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}

	for i := range forged {
		select {
		case got := <-evCh:
			if got.Type != "focus" || got.Bridge != "gnome-shell" {
				t.Fatalf("forged[%d]: got type=%q bridge=%q, want focus/gnome-shell", i, got.Type, got.Bridge)
			}
			if got.IdleMs != 0 || got.WindowOK || got.MediaOK || got.Playing || got.AudioOutput != "" || got.MediaTitle != "" || got.MediaArtist != "" {
				t.Fatalf("forged[%d]: non-focus fields leaked: %+v", i, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for sanitized event %d", i)
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("serveBridgeSocket did not stop on context cancel")
	}
}

func TestHandleHelperEventGatesFocusOnScreenActive(t *testing.T) {
	u := config.MonitoredUser{
		Username:  "alex",
		AccountID: "1001",
		DeviceID:  "pc-linux-alex",
	}
	eng := tracker.NewEngine(map[string]string{u.AccountID: u.DeviceID})
	hh := &helperHandle{}
	screenActive := false

	// 1. Focus and PiP events while screen is inactive must still mark windowOK but open no sessions.
	handleHelperEvent(
		hh,
		u,
		1001,
		ipc.HelperEvent{Type: "focus", AppID: "firefox", KeepAbove: true},
		eng,
		func(string) bool { return screenActive },
		func(string, bool, int64) {},
		func(string, string) {},
		1_700_000_000_000,
		10_000,
	)

	hh.mu.Lock()
	windowOK := hh.windowOK
	lastAlive := hh.lastAliveMs
	hh.mu.Unlock()
	if !windowOK || lastAlive != 10_000 {
		t.Fatalf("expected windowOK=true and lastAliveMs=10000, got windowOK=%v lastAliveMs=%d", windowOK, lastAlive)
	}

	snap := eng.FlushAndChunk(u.DeviceID, 1_700_000_060_000)
	if len(snap.AppSessions) != 0 || len(snap.PipSessions) != 0 {
		t.Fatalf("expected no foreground or PiP sessions while screen inactive, got apps=%+v pips=%+v", snap.AppSessions, snap.PipSessions)
	}

	// 2. Once screen is active, focus and PiP events open sessions normally.
	screenActive = true
	handleHelperEvent(
		hh,
		u,
		1001,
		ipc.HelperEvent{Type: "focus", AppID: "firefox", KeepAbove: true},
		eng,
		func(string) bool { return screenActive },
		func(string, bool, int64) {},
		func(string, string) {},
		1_700_000_060_000,
		70_000,
	)
	snap = eng.FlushAndChunk(u.DeviceID, 1_700_000_120_000)
	if len(snap.AppSessions) != 1 || len(snap.PipSessions) != 1 {
		t.Fatalf("expected 1 foreground and 1 PiP session while screen active, got apps=%+v pips=%+v", snap.AppSessions, snap.PipSessions)
	}
}
