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

	"phone_mon/desktop/internal/localui"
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

func TestServeActivitySocketCreatesSocketAndServesUnmonitored(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "sub", "activity.sock")
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeActivitySocket(ctx, sockPath, func(_ context.Context, _ string) (store.LocalActivitySummary, bool, error) {
			return store.LocalActivitySummary{}, false, nil
		})
	}()

	var conn net.Conn
	var dialErr error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr = net.DialTimeout("unix", sockPath, 200*time.Millisecond)
		if dialErr == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if dialErr != nil {
		t.Fatalf("dial ServeActivitySocket: %v", dialErr)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = conn.Close()
	}()

	var resp map[string]string
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "unmonitored" {
		t.Fatalf("unexpected status response: %v", resp)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeActivitySocket returned error: %v", err)
	}
}

func TestServeControlListenerRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "control.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	myUID := strconv.Itoa(os.Getuid())

	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeControlListener(ctx, ln, func(_ context.Context, uidStr string, req localui.ControlRequest) localui.ControlResponse {
			if uidStr != myUID {
				return localui.ControlResponse{Monitored: false}
			}
			if req.Action == localui.ActionStatus {
				return localui.ControlResponse{
					Monitored: true,
					Status: &localui.StatusSnapshot{
						DeviceLabel:           "Linux Test",
						AppVersion:            "1.0.0",
						ReportIntervalMinutes: 15,
						Healthy:               true,
						AutoUpdateEnabled:     true,
					},
				}
			}
			return localui.ControlResponse{Monitored: true, Error: "unknown"}
		})
	}()

	cli := ControlClient{SocketPath: sockPath}
	resp, err := cli.Do(ctx, localui.ControlRequest{Action: localui.ActionStatus})
	if err != nil {
		t.Fatalf("ControlClient.Do: %v", err)
	}
	if !resp.Monitored || resp.Status == nil || resp.Status.DeviceLabel != "Linux Test" {
		t.Fatalf("unexpected control response: %+v", resp)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeControlListener returned error: %v", err)
	}
}

func TestServeControlSocketRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "sub", "control.sock")
	myUID := strconv.Itoa(os.Getuid())

	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeControlSocket(ctx, sockPath, func(_ context.Context, uidStr string, req localui.ControlRequest) localui.ControlResponse {
			if uidStr != myUID {
				return localui.ControlResponse{Monitored: false}
			}
			return localui.ControlResponse{
				Monitored: true,
				Action:    &localui.ActionResult{OK: true, Message: "action:" + req.Action},
			}
		})
	}()

	cli := ControlClient{SocketPath: sockPath}
	var resp localui.ControlResponse
	var callErr error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp, callErr = cli.Do(ctx, localui.ControlRequest{Action: localui.ActionSyncNow})
		if callErr == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if callErr != nil {
		t.Fatalf("ControlClient.Do over ServeControlSocket: %v", callErr)
	}
	if !resp.Monitored || resp.Action == nil || !resp.Action.OK || resp.Action.Message != "action:"+localui.ActionSyncNow {
		t.Fatalf("unexpected control socket response: %+v", resp)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeControlSocket returned error: %v", err)
	}
}
