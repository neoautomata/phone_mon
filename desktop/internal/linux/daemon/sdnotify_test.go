//go:build linux

package daemon

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestSDNotifySendsDatagram(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "notify.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{
		Name: sockPath,
		Net:  "unixgram",
	})
	if err != nil {
		t.Fatalf("listen unixgram: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = conn.Close()
	}()

	t.Setenv("NOTIFY_SOCKET", sockPath)
	if err := sdNotify("READY=1\n"); err != nil {
		t.Fatalf("sdNotify: %v", err)
	}

	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read datagram: %v", err)
	}
	if got := string(buf[:n]); got != "READY=1\n" {
		t.Fatalf("got %q, want %q", got, "READY=1\n")
	}
}

func TestSDNotifyNoopWhenUnset(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	if err := sdNotify("READY=1\n"); err != nil {
		t.Fatalf("expected nil when NOTIFY_SOCKET is unset, got %v", err)
	}
}

func TestStartWatchdogSendsPeriodicPing(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "watchdog.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{
		Name: sockPath,
		Net:  "unixgram",
	})
	if err != nil {
		t.Fatalf("listen unixgram: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = conn.Close()
	}()

	t.Setenv("NOTIFY_SOCKET", sockPath)
	t.Setenv("WATCHDOG_USEC", "200000")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startWatchdog(ctx)

	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read watchdog datagram: %v", err)
	}
	if got := string(buf[:n]); got != "WATCHDOG=1\n" {
		t.Fatalf("got %q, want %q", got, "WATCHDOG=1\n")
	}
}
