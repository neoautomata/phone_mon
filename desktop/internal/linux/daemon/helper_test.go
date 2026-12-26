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

	"phone_mon/desktop/internal/linux/ipc"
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
			t.Fatalf("expected default focus type, got %q", ev.Type)
		}
		if ev.PID != 777 {
			t.Fatalf("expected PID 777, got %d", ev.PID)
		}
		if len(ev.AppID) != helperMaxFieldBytes || len(ev.WMClass) != helperMaxFieldBytes || len(ev.MediaTitle) != helperMaxFieldBytes {
			t.Fatalf("expected truncated fields (%d), got %d/%d/%d",
				helperMaxFieldBytes, len(ev.AppID), len(ev.WMClass), len(ev.MediaTitle))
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
