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
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"phone_mon/desktop/internal/linux/ipc"
	"phone_mon/desktop/internal/linux/pipewire"
)

const (
	bridgeMaxConcurrent = 8
	bridgeReadTimeout   = 5 * time.Second
	bridgeMaxLineBytes  = 16 * 1024
	helperMaxFieldBytes = 512
)

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func sanitizeHelperEvent(ev ipc.HelperEvent) ipc.HelperEvent {
	ev.AppID = truncateUTF8(ev.AppID, helperMaxFieldBytes)
	ev.WMClass = truncateUTF8(ev.WMClass, helperMaxFieldBytes)
	ev.MediaTitle = truncateUTF8(ev.MediaTitle, helperMaxFieldBytes)
	ev.MediaArtist = truncateUTF8(ev.MediaArtist, helperMaxFieldBytes)
	return ev
}

// RunHelper runs the unprivileged per-session user helper for phonemon-agentd.
// It streams GNOME bridge focus events from $XDG_RUNTIME_DIR/phonemon-bridge.sock,
// PipeWire audio streams, and 5-second keepalives over inherited socketpair fd 3.
// The root daemon keeps windowOK false until a desktop bridge reports focus.
func RunHelper(ctx context.Context) error {
	parentConn := os.NewFile(3, "daemon-socketpair")
	if parentConn == nil {
		return os.ErrInvalid
	}
	defer func() {
		// Ignore close error on process exit.
		_ = parentConn.Close()
	}()

	helperCtx, helperCancel := context.WithCancel(ctx)
	defer helperCancel()

	var writeMu sync.Mutex
	send := func(ev ipc.HelperEvent) {
		ev = sanitizeHelperEvent(ev)
		ev.TimestampMs = time.Now().UnixMilli()
		raw, err := json.Marshal(ev)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := parentConn.Write(append(raw, '\n')); err != nil {
			// Parent closed the socketpair. Stop the helper to avoid an orphan process.
			helperCancel()
		}
	}

	// 1. Send a keepalive every 5 seconds so the root daemon detects SIGSTOP freezes.
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-helperCtx.Done():
				return
			case <-t.C:
				send(ipc.HelperEvent{Type: "keepalive"})
			}
		}
	}()

	// 2. Listen on $XDG_RUNTIME_DIR/phonemon-bridge.sock for GNOME Shell extension events.
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		go serveBridgeSocket(helperCtx, filepath.Join(runtimeDir, "phonemon-bridge.sock"), send)
	}

	// 2b. Listen on the session D-Bus for KDE Plasma 6 KWin ReportFocus calls.
	go watchKWinDBus(helperCtx, send)

	// 2c. Watch active X11 windows when DISPLAY is set and Wayland is absent.
	go watchX11Focus(helperCtx, send)

	// 2d. Watch wlroots (Hyprland or Sway) active windows when WAYLAND_DISPLAY is set.
	go watchWlrootsFocus(helperCtx, send)

	// 3. Stream PipeWire audio playback and sink classification via pw-dump -m.
	go watchPipeWire(helperCtx, send)

	// 4. Poll GNOME Mutter / freedesktop ScreenSaver D-Bus idle timer every 15 seconds.
	go watchSessionIdle(helperCtx, send)

	<-helperCtx.Done()
	return nil
}

func serveBridgeSocket(ctx context.Context, sockPath string, send func(ipc.HelperEvent)) {
	// Remove any stale socket file before binding. Missing file is normal.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		// Close listener if permission hardening fails.
		_ = ln.Close()
		// Remove socket file if permission hardening fails.
		_ = os.Remove(sockPath)
		return
	}
	go func() {
		<-ctx.Done()
		// Ignore close error during helper shutdown.
		_ = ln.Close()
		// Ignore unlink error during helper shutdown.
		_ = os.Remove(sockPath)
	}()

	sem := make(chan struct{}, bridgeMaxConcurrent)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// Ignore close error during helper shutdown.
			_ = conn.Close()
			return
		}
		go func(c net.Conn) {
			defer func() {
				<-sem
				// Ignore close error after reading one bridge event.
				_ = c.Close()
			}()
			if err := c.SetReadDeadline(time.Now().Add(bridgeReadTimeout)); err != nil {
				return
			}
			sc := bufio.NewScanner(c)
			sc.Buffer(make([]byte, 0, 4*1024), bridgeMaxLineBytes)
			for sc.Scan() {
				var ev ipc.HelperEvent
				if err := json.Unmarshal(sc.Bytes(), &ev); err == nil {
					send(sanitizeHelperEvent(ipc.HelperEvent{
						Type:      "focus",
						Bridge:    "gnome-shell",
						AppID:     ev.AppID,
						WMClass:   ev.WMClass,
						PID:       ev.PID,
						KeepAbove: ev.KeepAbove,
					}))
				}
			}
		}(conn)
	}
}

func watchPipeWire(ctx context.Context, send func(ipc.HelperEvent)) {
	activeByPID := make(map[int]pipewire.ActiveStream)
	stopActiveStreams := func() {
		for pid, prev := range activeByPID {
			send(ipc.HelperEvent{
				Type:        "media",
				PID:         pid,
				AppID:       prev.Binary,
				Playing:     false,
				AudioOutput: prev.AudioOutput,
			})
		}
		clear(activeByPID)
	}

	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, "pw-dump", "-m")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		if err := cmd.Start(); err != nil {
			stopActiveStreams()
			send(ipc.HelperEvent{Type: "bridge_status", Bridge: "pipewire", MediaOK: false})
			time.Sleep(10 * time.Second)
			continue
		}
		send(ipc.HelperEvent{Type: "bridge_status", Bridge: "pipewire", MediaOK: true})

		if err := pipewire.ReadStream(stdout, func(streams []pipewire.ActiveStream) {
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
		}); err != nil && ctx.Err() == nil {
			send(ipc.HelperEvent{Type: "bridge_status", Bridge: "pipewire", MediaOK: false})
		}
		stopActiveStreams()
		// Reap pw-dump before restarting the monitor loop.
		_ = cmd.Wait()
		time.Sleep(3 * time.Second)
	}
}

func watchSessionIdle(ctx context.Context, send func(ipc.HelperEvent)) {
	if _, err := exec.LookPath("gdbus"); err != nil {
		return
	}
	poll := func() {
		if ms, ok := querySessionIdleMs(ctx); ok {
			send(ipc.HelperEvent{Type: "idle", IdleMs: ms})
		}
	}
	poll()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			poll()
		}
	}
}

func querySessionIdleMs(ctx context.Context) (int64, bool) {
	queries := [][]string{
		{
			"call", "--session",
			"--dest", "org.gnome.Mutter.IdleMonitor",
			"--object-path", "/org/gnome/Mutter/IdleMonitor/Core",
			"--method", "org.gnome.Mutter.IdleMonitor.GetIdletime",
		},
		{
			"call", "--session",
			"--dest", "org.freedesktop.ScreenSaver",
			"--object-path", "/org/freedesktop/ScreenSaver",
			"--method", "org.freedesktop.ScreenSaver.GetSessionIdleTime",
		},
	}
	for _, args := range queries {
		qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		out, err := exec.CommandContext(qCtx, "gdbus", args...).Output()
		cancel()
		if err != nil {
			continue
		}
		if ms, ok := parseGdbusIdleMs(string(out)); ok {
			return ms, true
		}
	}
	return 0, false
}

// parseGdbusIdleMs extracts the millisecond count from gdbus output such as "(uint64 42500,)" or "(uint32 12000,)".
func parseGdbusIdleMs(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "(")
	trimmed = strings.TrimSuffix(trimmed, ")")
	trimmed = strings.TrimSuffix(trimmed, ",")
	trimmed = strings.TrimSpace(trimmed)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return 0, false
	}
	valStr := fields[len(fields)-1]
	n, err := strconv.ParseInt(valStr, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
