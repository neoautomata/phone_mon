//go:build linux

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
	"phone_mon/desktop/internal/linux/pipewire"
)

// RunHelper executes the unprivileged per-session user helper spawned by phonemon-agentd.
// It streams GNOME/KWin bridge focus events, PipeWire audio streams, and 5-second keepalives
// back to the root daemon over inherited socketpair file descriptor 3.
func RunHelper(ctx context.Context) error {
	parentConn := os.NewFile(3, "daemon-socketpair")
	if parentConn == nil {
		return os.ErrInvalid
	}
	defer func() { _ = parentConn.Close() }()

	var writeMu sync.Mutex
	send := func(ev ipc.HelperEvent) {
		ev.TimestampMs = time.Now().UnixMilli()
		raw, err := json.Marshal(ev)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = parentConn.Write(append(raw, '\n'))
	}

	// 1. Keepalive loop every 5 seconds so root daemon detects SIGSTOP freezes.
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				send(ipc.HelperEvent{Type: "keepalive"})
			}
		}
	}()

	// 2. Listen on $XDG_RUNTIME_DIR/phonemon-bridge.sock for GNOME Shell extension events.
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		go serveBridgeSocket(ctx, filepath.Join(runtimeDir, "phonemon-bridge.sock"), send)
	}

	// 3. Stream PipeWire audio playback and sink classification via `pw-dump -m`.
	go watchPipeWire(ctx, send)

	<-ctx.Done()
	return nil
}

func serveBridgeSocket(ctx context.Context, sockPath string, send func(ipc.HelperEvent)) {
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return
	}
	_ = os.Chmod(sockPath, 0o600)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			sc := bufio.NewScanner(c)
			for sc.Scan() {
				var ev ipc.HelperEvent
				if err := json.Unmarshal(sc.Bytes(), &ev); err == nil {
					if ev.Type == "" {
						ev.Type = "focus"
					}
					send(ev)
				}
			}
		}(conn)
	}
}

func watchPipeWire(ctx context.Context, send func(ipc.HelperEvent)) {
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, "pw-dump", "-m")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		if err := cmd.Start(); err != nil {
			send(ipc.HelperEvent{Type: "bridge_status", WindowOK: true, MediaOK: false})
			time.Sleep(10 * time.Second)
			continue
		}

		activeByPID := make(map[int]pipewire.ActiveStream)
		_ = pipewire.ReadStream(stdout, func(streams []pipewire.ActiveStream) {
			seen := make(map[int]pipewire.ActiveStream, len(streams))
			for _, s := range streams {
				seen[s.PID] = s
				send(ipc.HelperEvent{
					Type:        "media",
					PID:         s.PID,
					AppID:       s.Binary,
					Playing:     true,
					AudioOutput: s.AudioOutput,
					MediaTitle:  s.MediaName,
				})
			}
			for pid, prev := range activeByPID {
				if _, stillPlaying := seen[pid]; !stillPlaying {
					send(ipc.HelperEvent{
						Type:        "media",
						PID:         pid,
						AppID:       prev.Binary,
						Playing:     false,
						AudioOutput: prev.AudioOutput,
					})
				}
			}
			activeByPID = seen
		})
		_ = cmd.Wait()
		time.Sleep(3 * time.Second)
	}
}
