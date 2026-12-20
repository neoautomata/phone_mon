//go:build linux

package ipc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"phone_mon/desktop/internal/store"
)

func TestServeActivityListenerAuthenticatesPeerUID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "activity.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	myUID := strconv.Itoa(os.Getuid())

	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeActivityListener(ctx, ln, func(_ context.Context, uidStr string) (store.LocalActivitySummary, bool, error) {
			if uidStr != myUID {
				return store.LocalActivitySummary{}, false, nil
			}
			return store.LocalActivitySummary{
				DeviceID:        "pc-linux-test",
				TotalScreenOnMs: 120_000,
			}, true, nil
		})
	}()

	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		t.Fatalf("dial activity socket: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = conn.Close()
	}()

	var got store.LocalActivitySummary
	if err := json.NewDecoder(conn).Decode(&got); err != nil {
		t.Fatalf("decode activity response: %v", err)
	}
	if got.DeviceID != "pc-linux-test" || got.TotalScreenOnMs != 120_000 {
		t.Fatalf("unexpected activity summary: %+v", got)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeActivityListener returned error: %v", err)
	}
}
