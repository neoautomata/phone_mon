//go:build linux

// Package ipc implements authenticated local IPC for Linux:
// 1. Socketpair JSON framing between the root daemon and per-session user helpers.
// 2. SO_PEERCRED-authenticated read-only 7-day activity Unix socket for monitored users.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/store"
)

// HelperEvent carries one telemetry or keepalive message from the unprivileged helper to the daemon.
type HelperEvent struct {
	Type        string `json:"type"` // "keepalive", "focus", "media", "bridge_status", "idle"
	TimestampMs int64  `json:"ts_ms"`
	Bridge      string `json:"bridge,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	WMClass     string `json:"wm_class,omitempty"`
	PID         int    `json:"pid,omitempty"`
	KeepAbove   bool   `json:"keep_above,omitempty"`
	Playing     bool   `json:"playing,omitempty"`
	AudioOutput string `json:"audio_output,omitempty"`
	MediaTitle  string `json:"media_title,omitempty"`
	MediaArtist string `json:"media_artist,omitempty"`
	WindowOK    bool   `json:"window_ok,omitempty"`
	MediaOK     bool   `json:"media_ok,omitempty"`
	IdleMs      int64  `json:"idle_ms,omitempty"`
}

// ActivityProvider returns the 7-day privacy-scoped activity summary for uidStr.
type ActivityProvider func(ctx context.Context, uidStr string) (store.LocalActivitySummary, bool, error)

// ServeActivitySocket serves read-only 7-day activity summaries over a Unix socket.
// The handler authenticates each client with kernel SO_PEERCRED and returns only that UID's data.
func ServeActivitySocket(ctx context.Context, sockPath string, provider ActivityProvider) error {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// Remove any stale socket file before binding. Missing file is normal.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen activity socket: %w", err)
	}
	// Allow local non-root monitored users to connect. SO_PEERCRED enforces per-UID isolation.
	if err := os.Chmod(sockPath, 0o666); err != nil {
		// Close the newly created listener after chmod fails.
		_ = ln.Close()
		return fmt.Errorf("chmod activity socket: %w", err)
	}
	return ServeActivityListener(ctx, ln, provider)
}

const maxConcurrentActivityConns = 8

// ServeActivityListener accepts Unix socket connections on ln and serves 7-day activity summaries.
func ServeActivityListener(ctx context.Context, ln net.Listener, provider ActivityProvider) error {
	go func() {
		<-ctx.Done()
		// Close the listener to unblock Accept during shutdown.
		_ = ln.Close()
	}()

	sem := make(chan struct{}, maxConcurrentActivityConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// Ignore close error because the server is shutting down.
			_ = conn.Close()
			return nil
		}
		go func(c net.Conn) {
			defer func() { <-sem }()
			handleActivityConn(ctx, c, provider)
		}(conn)
	}
}

func handleActivityConn(ctx context.Context, conn net.Conn, provider ActivityProvider) {
	defer func() {
		// Ignore close error after serving a single request.
		_ = conn.Close()
	}()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}

	uid, err := peerUID(conn)
	if err != nil {
		return
	}
	summary, ok, err := provider(ctx, strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		// Ignore write error if the client already disconnected.
		_ = json.NewEncoder(conn).Encode(map[string]string{"error": "failed to load activity"})
		return
	}
	if !ok {
		// Ignore write error if the client already disconnected.
		_ = json.NewEncoder(conn).Encode(map[string]string{"status": "unmonitored"})
		return
	}
	// Ignore write error if the client already disconnected.
	_ = json.NewEncoder(conn).Encode(summary)
}

func peerUID(conn net.Conn) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("connection is not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return cred.Uid, nil
}

// ServeControlSocket serves SO_PEERCRED-authenticated local UI control commands over a Unix socket.
func ServeControlSocket(ctx context.Context, sockPath string, handler localui.ControlHandler) error {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		return fmt.Errorf("create control socket dir: %w", err)
	}
	// Ignore remove error because a stale socket file may not exist yet.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen control socket: %w", err)
	}
	if err := os.Chmod(sockPath, 0o666); err != nil {
		// Ignore close error because the chmod error takes precedence.
		_ = ln.Close()
		return fmt.Errorf("chmod control socket: %w", err)
	}
	return ServeControlListener(ctx, ln, handler)
}

// ServeControlListener accepts Unix socket connections on ln and dispatches local UI control requests.
func ServeControlListener(ctx context.Context, ln net.Listener, handler localui.ControlHandler) error {
	go func() {
		<-ctx.Done()
		// Close unblocks Accept when the service context cancels.
		_ = ln.Close()
	}()

	sem := make(chan struct{}, maxConcurrentActivityConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// Ignore close error on an unserved connection during shutdown.
			_ = conn.Close()
			return nil
		}
		go func(c net.Conn) {
			defer func() { <-sem }()
			handleControlConn(ctx, c, handler)
		}(conn)
	}
}

func handleControlConn(ctx context.Context, conn net.Conn, handler localui.ControlHandler) {
	defer func() {
		// Ignore close error after completing the control socket exchange.
		_ = conn.Close()
	}()
	if err := conn.SetDeadline(time.Now().Add(35 * time.Second)); err != nil {
		return
	}
	uid, err := peerUID(conn)
	if err != nil {
		return
	}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 1024), 4096)
	if !scanner.Scan() {
		return
	}
	var req localui.ControlRequest
	if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
		// Ignore write error if the client disconnected before reading the error response.
		_ = json.NewEncoder(conn).Encode(localui.ControlResponse{Error: "invalid control request"})
		return
	}
	reqTimeout := 30 * time.Second
	if req.Action == localui.ActionTriggerUpdate {
		reqTimeout = 3*time.Minute + 5*time.Second
		if err := conn.SetDeadline(time.Now().Add(3*time.Minute + 15*time.Second)); err != nil {
			return
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()
	resp := handler(reqCtx, strconv.FormatUint(uint64(uid), 10), req)
	// Ignore write error if the client disconnected before reading the response.
	_ = json.NewEncoder(conn).Encode(resp)
}

// ControlClient implements localui.Client over a Linux Unix domain socket.
type ControlClient struct {
	SocketPath string
}

// Do sends one control request to phonemon-agentd and returns the authenticated response.
func (c ControlClient) Do(ctx context.Context, req localui.ControlRequest) (localui.ControlResponse, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.SocketPath)
	if err != nil {
		return localui.ControlResponse{}, err
	}
	defer func() {
		// Ignore close error after reading or failing to read the control response.
		_ = conn.Close()
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return localui.ControlResponse{}, err
		}
	} else {
		if err := conn.SetDeadline(time.Now().Add(35 * time.Second)); err != nil {
			return localui.ControlResponse{}, err
		}
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return localui.ControlResponse{}, err
	}
	var resp localui.ControlResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return localui.ControlResponse{}, err
	}
	return resp, nil
}
