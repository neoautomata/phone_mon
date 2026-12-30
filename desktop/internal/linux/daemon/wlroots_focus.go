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
	"strings"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
)

type wlrootsFocus struct {
	PID       int
	AppID     string
	WMClass   string
	KeepAbove bool
}

type hyprEvent struct {
	Kind    string // "activewindow" or "activewindowv2"
	Class   string
	Title   string
	Address string
}

// watchWlrootsFocus monitors active window focus on Hyprland or Sway when WAYLAND_DISPLAY is set.
func watchWlrootsFocus(ctx context.Context, send func(ipc.HelperEvent)) {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		return
	}
	if sig := strings.TrimSpace(os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")); sig != "" {
		watchHyprlandFocus(ctx, sig, send)
		return
	}
	if sock := strings.TrimSpace(os.Getenv("SWAYSOCK")); sock != "" {
		watchSwayFocus(ctx, send)
	}
}

func watchHyprlandFocus(ctx context.Context, sig string, send func(ipc.HelperEvent)) {
	if strings.Contains(sig, "/") || strings.Contains(sig, "..") {
		return
	}
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return
	}
	sockPath := filepath.Join(runtimeDir, "hypr", sig, ".socket2.sock")
	hasHyprctl := false
	if _, err := exec.LookPath("hyprctl"); err == nil {
		hasHyprctl = true
	}

	for ctx.Err() == nil {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		conn, err := dialer.DialContext(ctx, "unix", sockPath)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		readHyprlandSocket(ctx, conn, hasHyprctl, send)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func readHyprlandSocket(ctx context.Context, conn net.Conn, hasHyprctl bool, send func(ipc.HelperEvent)) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Close the Hyprland socket to unblock pending scans on shutdown.
			_ = conn.Close()
		case <-done:
		}
	}()
	defer func() {
		// Ignore close error on Hyprland socket teardown.
		_ = conn.Close()
	}()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 4*1024), 16*1024)
	for sc.Scan() {
		ev, ok := parseHyprlandEvent(sc.Text())
		if !ok {
			continue
		}
		if hasHyprctl {
			if focus, ok := queryHyprctlActiveWindow(ctx); ok {
				send(sanitizeHelperEvent(ipc.HelperEvent{
					Type:      "focus",
					PID:       focus.PID,
					AppID:     focus.AppID,
					WMClass:   focus.WMClass,
					KeepAbove: focus.KeepAbove,
				}))
				continue
			}
		}
		if ev.Kind == "activewindow" && ev.Class != "" {
			send(sanitizeHelperEvent(ipc.HelperEvent{
				Type:      "focus",
				AppID:     ev.Class,
				WMClass:   ev.Class,
				KeepAbove: hasPiPHint(ev.Title) || hasPiPHint(ev.Class),
			}))
		}
	}
}

func queryHyprctlActiveWindow(ctx context.Context) (wlrootsFocus, bool) {
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qCtx, "hyprctl", "activewindow", "-j").Output()
	if err != nil {
		return wlrootsFocus{}, false
	}
	return parseHyprctlActiveWindow(out)
}

// parseHyprlandEvent parses one line from Hyprland's .socket2.sock stream.
func parseHyprlandEvent(line string) (hyprEvent, bool) {
	kind, payload, ok := strings.Cut(strings.TrimSpace(line), ">>")
	if !ok {
		return hyprEvent{}, false
	}
	switch kind {
	case "activewindow":
		// Ignore the found boolean because title is optional when payload has no comma.
		class, title, _ := strings.Cut(payload, ",")
		class = strings.TrimSpace(class)
		title = strings.TrimSpace(title)
		if class == "" && title == "" {
			return hyprEvent{}, false
		}
		return hyprEvent{Kind: "activewindow", Class: class, Title: title}, true
	case "activewindowv2":
		addr := strings.TrimSpace(payload)
		if addr == "" || addr == "0" {
			return hyprEvent{}, false
		}
		return hyprEvent{Kind: "activewindowv2", Address: addr}, true
	default:
		return hyprEvent{}, false
	}
}

// parseHyprctlActiveWindow parses JSON output from `hyprctl activewindow -j`.
func parseHyprctlActiveWindow(raw []byte) (wlrootsFocus, bool) {
	var win struct {
		Class    string `json:"class"`
		Title    string `json:"title"`
		PID      int    `json:"pid"`
		Floating bool   `json:"floating"`
		Pinned   bool   `json:"pinned"`
	}
	if err := json.Unmarshal(raw, &win); err != nil {
		return wlrootsFocus{}, false
	}
	class := strings.TrimSpace(win.Class)
	if class == "" && win.PID <= 0 {
		return wlrootsFocus{}, false
	}
	keepAbove := (win.Floating || win.Pinned) && (hasPiPHint(win.Title) || hasPiPHint(class))
	return wlrootsFocus{
		PID:       max(win.PID, 0),
		AppID:     class,
		WMClass:   class,
		KeepAbove: keepAbove,
	}, true
}

func watchSwayFocus(ctx context.Context, send func(ipc.HelperEvent)) {
	if _, err := exec.LookPath("swaymsg"); err != nil {
		return
	}
	for ctx.Err() == nil {
		runSwayFocusOnce(ctx, send)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func runSwayFocusOnce(ctx context.Context, send func(ipc.HelperEvent)) {
	cmd := exec.CommandContext(ctx, "swaymsg", "-t", "subscribe", "-m", `["window"]`)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	defer func() {
		// Reap swaymsg after stdout closes or context cancels.
		_ = cmd.Wait()
	}()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 8*1024), 64*1024)
	for sc.Scan() {
		focus, ok := parseSwayWindowEvent(sc.Bytes())
		if !ok {
			continue
		}
		send(sanitizeHelperEvent(ipc.HelperEvent{
			Type:      "focus",
			PID:       focus.PID,
			AppID:     focus.AppID,
			WMClass:   focus.WMClass,
			KeepAbove: focus.KeepAbove,
		}))
	}
}

// parseSwayWindowEvent parses one JSON event emitted by `swaymsg -t subscribe -m '["window"]'`.
func parseSwayWindowEvent(raw []byte) (wlrootsFocus, bool) {
	var ev struct {
		Change    string `json:"change"`
		Container struct {
			PID              int    `json:"pid"`
			AppID            string `json:"app_id"`
			Name             string `json:"name"`
			Type             string `json:"type"`
			Floating         string `json:"floating"`
			WindowProperties struct {
				Class string `json:"class"`
			} `json:"window_properties"`
		} `json:"container"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return wlrootsFocus{}, false
	}
	if ev.Change != "focus" {
		return wlrootsFocus{}, false
	}
	appID := strings.TrimSpace(ev.Container.AppID)
	wmClass := strings.TrimSpace(ev.Container.WindowProperties.Class)
	if appID == "" {
		appID = wmClass
	}
	if wmClass == "" {
		wmClass = appID
	}
	if appID == "" && ev.Container.PID <= 0 {
		return wlrootsFocus{}, false
	}
	isFloating := ev.Container.Type == "floating_con" ||
		ev.Container.Floating == "user_on" ||
		ev.Container.Floating == "auto_on"
	keepAbove := isFloating && (hasPiPHint(ev.Container.Name) || hasPiPHint(appID))
	return wlrootsFocus{
		PID:       max(ev.Container.PID, 0),
		AppID:     appID,
		WMClass:   wmClass,
		KeepAbove: keepAbove,
	}, true
}
