//go:build linux

package daemon

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
)

func TestParseHyprlandEvent(t *testing.T) {
	cases := []struct {
		line   string
		want   hyprEvent
		wantOK bool
	}{
		{
			line:   "activewindow>>firefox,Picture-in-Picture",
			want:   hyprEvent{Kind: "activewindow", Class: "firefox", Title: "Picture-in-Picture"},
			wantOK: true,
		},
		{
			line:   "activewindow>>code,a,b,c",
			want:   hyprEvent{Kind: "activewindow", Class: "code", Title: "a,b,c"},
			wantOK: true,
		},
		{
			line:   "activewindowv2>>55a1bcdef0",
			want:   hyprEvent{Kind: "activewindowv2", Address: "55a1bcdef0"},
			wantOK: true,
		},
		{line: "activewindowv2>>0", wantOK: false},
		{line: "activewindow>>,", wantOK: false},
		{line: "workspace>>2", wantOK: false},
		{line: "invalid-line", wantOK: false},
	}
	for _, tc := range cases {
		got, ok := parseHyprlandEvent(tc.line)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("parseHyprlandEvent(%q) = (%+v, %v), want (%+v, %v)", tc.line, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestParseHyprctlActiveWindow(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		want   wlrootsFocus
		wantOK bool
	}{
		{
			name:   "floating pip window",
			raw:    `{"class":"firefox","title":"Picture-in-Picture","pid":4040,"floating":true,"pinned":true}`,
			want:   wlrootsFocus{PID: 4040, AppID: "firefox", WMClass: "firefox", KeepAbove: true},
			wantOK: true,
		},
		{
			name:   "tiled regular window",
			raw:    `{"class":"kitty","title":"zsh","pid":5050,"floating":false,"pinned":false}`,
			want:   wlrootsFocus{PID: 5050, AppID: "kitty", WMClass: "kitty", KeepAbove: false},
			wantOK: true,
		},
		{
			name:   "empty json object",
			raw:    `{}`,
			wantOK: false,
		},
		{
			name:   "malformed json",
			raw:    `{bad`,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseHyprctlActiveWindow([]byte(tc.raw))
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseHyprctlActiveWindow = (%+v, %v), want (%+v, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestParseSwayWindowEvent(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		want   wlrootsFocus
		wantOK bool
	}{
		{
			name:   "wayland native focus",
			raw:    `{"change":"focus","container":{"pid":1111,"app_id":"org.mozilla.firefox","name":"Home","type":"con","floating":"auto_off"}}`,
			want:   wlrootsFocus{PID: 1111, AppID: "org.mozilla.firefox", WMClass: "org.mozilla.firefox", KeepAbove: false},
			wantOK: true,
		},
		{
			name:   "floating pip focus",
			raw:    `{"change":"focus","container":{"pid":2222,"app_id":"firefox","name":"Picture-in-Picture","type":"floating_con","floating":"user_on"}}`,
			want:   wlrootsFocus{PID: 2222, AppID: "firefox", WMClass: "firefox", KeepAbove: true},
			wantOK: true,
		},
		{
			name:   "xwayland window_properties fallback",
			raw:    `{"change":"focus","container":{"pid":3333,"app_id":null,"name":"Steam","type":"con","window_properties":{"class":"steam"}}}`,
			want:   wlrootsFocus{PID: 3333, AppID: "steam", WMClass: "steam", KeepAbove: false},
			wantOK: true,
		},
		{
			name:   "non-focus change ignored",
			raw:    `{"change":"title","container":{"pid":1111,"app_id":"firefox","name":"Updated"}}`,
			wantOK: false,
		},
		{
			name:   "malformed json",
			raw:    `not-json`,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseSwayWindowEvent([]byte(tc.raw))
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseSwayWindowEvent = (%+v, %v), want (%+v, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestReadHyprlandSocketLoopback(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "hypr.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = ln.Close()
	}()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() {
			// Ignore close error after writing test events.
			_ = conn.Close()
		}()
		// Ignore write error if the client closed early.
		_, _ = conn.Write([]byte("workspace>>1\nactivewindow>>firefox,Picture-in-Picture\n"))
	}()

	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	evCh := make(chan ipc.HelperEvent, 2)
	readHyprlandSocket(context.Background(), conn, false, func(ev ipc.HelperEvent) {
		evCh <- ev
	})

	select {
	case ev := <-evCh:
		if ev.Type != "focus" || ev.AppID != "firefox" || !ev.KeepAbove {
			t.Fatalf("unexpected Hyprland focus event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Hyprland focus event")
	}
}
