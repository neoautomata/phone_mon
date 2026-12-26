//go:build linux

package daemon

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
)

type x11WindowInfo struct {
	PID     int
	WMClass string
	Title   string
	Above   bool
}

// watchX11Focus monitors active X11 window changes via xprop when DISPLAY is set and Wayland is absent.
func watchX11Focus(ctx context.Context, send func(ipc.HelperEvent)) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" || strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		return
	}
	if _, err := exec.LookPath("xprop"); err != nil {
		return
	}

	for ctx.Err() == nil {
		runX11FocusOnce(ctx, send)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func runX11FocusOnce(ctx context.Context, send func(ipc.HelperEvent)) {
	cmd := exec.CommandContext(ctx, "xprop", "-root", "-spy", "_NET_ACTIVE_WINDOW")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	defer func() {
		// Reap xprop after stdout closes or context cancels.
		_ = cmd.Wait()
	}()

	var lastWinID string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 4*1024), 16*1024)
	for sc.Scan() {
		winID, ok := parseX11ActiveWindowID(sc.Text())
		if !ok || winID == lastWinID {
			continue
		}
		lastWinID = winID
		info, ok := queryX11WindowInfo(ctx, winID)
		if !ok {
			continue
		}
		send(sanitizeHelperEvent(ipc.HelperEvent{
			Type:      "focus",
			PID:       info.PID,
			AppID:     info.WMClass,
			WMClass:   info.WMClass,
			KeepAbove: isX11PiP(info),
		}))
	}
}

func queryX11WindowInfo(ctx context.Context, winID string) (x11WindowInfo, bool) {
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(
		qCtx,
		"xprop", "-id", winID,
		"_NET_WM_PID", "WM_CLASS", "_NET_WM_NAME", "WM_NAME", "_NET_WM_STATE",
	).Output()
	if err != nil {
		return x11WindowInfo{}, false
	}
	info := parseX11WindowProps(string(out))
	if info.PID <= 0 && info.WMClass == "" && info.Title == "" {
		return x11WindowInfo{}, false
	}
	return info, true
}

// parseX11ActiveWindowID extracts a non-zero hex X11 window ID from an xprop _NET_ACTIVE_WINDOW line.
func parseX11ActiveWindowID(line string) (string, bool) {
	idx := strings.Index(line, "#")
	if idx < 0 {
		return "", false
	}
	rest := strings.TrimSpace(line[idx+1:])
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = strings.TrimSpace(rest[:comma])
	}
	if !strings.HasPrefix(rest, "0x") && !strings.HasPrefix(rest, "0X") {
		return "", false
	}
	val, err := strconv.ParseUint(rest[2:], 16, 64)
	if err != nil || val == 0 {
		return "", false
	}
	return "0x" + strings.ToLower(rest[2:]), true
}

// parseX11WindowProps parses xprop output for _NET_WM_PID, WM_CLASS, _NET_WM_NAME, WM_NAME, and _NET_WM_STATE.
func parseX11WindowProps(raw string) x11WindowInfo {
	var info x11WindowInfo
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lhs, rhs, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		lhs = strings.TrimSpace(lhs)
		rhs = strings.TrimSpace(rhs)

		switch {
		case strings.HasPrefix(lhs, "_NET_WM_PID"):
			if pid, err := strconv.Atoi(rhs); err == nil && pid > 0 {
				info.PID = pid
			}
		case strings.HasPrefix(lhs, "WM_CLASS"):
			quoted := extractQuotedStrings(rhs)
			if len(quoted) >= 2 && quoted[1] != "" {
				info.WMClass = quoted[1]
			} else if len(quoted) >= 1 {
				info.WMClass = quoted[0]
			}
		case strings.HasPrefix(lhs, "_NET_WM_NAME"):
			if quoted := extractQuotedStrings(rhs); len(quoted) > 0 && quoted[0] != "" {
				info.Title = quoted[0]
			}
		case strings.HasPrefix(lhs, "WM_NAME") && info.Title == "":
			if quoted := extractQuotedStrings(rhs); len(quoted) > 0 && quoted[0] != "" {
				info.Title = quoted[0]
			}
		case strings.HasPrefix(lhs, "_NET_WM_STATE"):
			if strings.Contains(rhs, "_NET_WM_STATE_ABOVE") {
				info.Above = true
			}
		}
	}
	return info
}

func extractQuotedStrings(s string) []string {
	var out []string
	for {
		start := strings.IndexByte(s, '"')
		if start < 0 {
			break
		}
		s = s[start+1:]
		var buf strings.Builder
		escaped := false
		closed := false
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if escaped {
				buf.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				out = append(out, buf.String())
				s = s[i+1:]
				closed = true
				break
			}
			buf.WriteByte(ch)
		}
		if !closed {
			break
		}
	}
	return out
}

func isX11PiP(info x11WindowInfo) bool {
	return info.Above && (hasPiPHint(info.Title) || hasPiPHint(info.WMClass))
}

func hasPiPHint(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "picture-in-picture") ||
		strings.Contains(lower, "picture in picture") ||
		lower == "pip" ||
		strings.Contains(lower, " pip ") ||
		strings.HasPrefix(lower, "pip ") ||
		strings.HasSuffix(lower, " pip")
}
