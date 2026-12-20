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

func TestServeActivitySocketAuthenticatesPeerUID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "activity.sock")
	myUID := strconv.Itoa(os.Getuid())

	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeActivitySocket(ctx, sockPath, func(_ context.Context, uidStr string) (store.LocalActivitySummary, bool, error) {
			if uidStr != myUID {
				return store.LocalActivitySummary{}, false, nil
			}
			return store.LocalActivitySummary{
				DeviceID:        "pc-linux-test",
				TotalScreenOnMs: 120_000,
			}, true, nil
		})
	}()

	// Wait briefly for listener creation.
	var conn net.Conn
	var err error
	for i := 0; i < 20; i++ {
		conn, err = net.DialTimeout("unix", sockPath, time.Second)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial activity socket: %v", err)
	}
	defer func() { _ = conn.Close() }()

	var got store.LocalActivitySummary
	if err := json.NewDecoder(conn).Decode(&got); err != nil {
		t.Fatalf("decode activity response: %v", err)
	}
	if got.DeviceID != "pc-linux-test" || got.TotalScreenOnMs != 120_000 {
		t.Fatalf("unexpected activity summary: %+v", got)
	}

	cancel()
	<-errCh
}
