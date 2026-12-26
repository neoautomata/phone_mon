//go:build linux

package daemon

import "testing"

func TestParseX11ActiveWindowID(t *testing.T) {
	cases := []struct {
		line   string
		wantID string
		wantOK bool
	}{
		{line: "_NET_ACTIVE_WINDOW(WINDOW): window id # 0x4200003", wantID: "0x4200003", wantOK: true},
		{line: "_NET_ACTIVE_WINDOW(WINDOW): window id # 0x420000A, 0x0", wantID: "0x420000a", wantOK: true},
		{line: "_NET_ACTIVE_WINDOW(WINDOW): window id # 0x0", wantID: "", wantOK: false},
		{line: "_NET_ACTIVE_WINDOW(WINDOW): not found.", wantID: "", wantOK: false},
		{line: "", wantID: "", wantOK: false},
	}
	for _, tc := range cases {
		got, ok := parseX11ActiveWindowID(tc.line)
		if got != tc.wantID || ok != tc.wantOK {
			t.Errorf("parseX11ActiveWindowID(%q) = (%q, %v), want (%q, %v)", tc.line, got, ok, tc.wantID, tc.wantOK)
		}
	}
}

func TestParseX11WindowPropsAndPiP(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    x11WindowInfo
		wantPiP bool
	}{
		{
			name: "firefox picture-in-picture above",
			raw: `_NET_WM_PID(CARDINAL) = 2468
WM_CLASS(STRING) = "Toolkit", "firefox"
_NET_WM_NAME(UTF8_STRING) = "Picture-in-Picture"
_NET_WM_STATE(ATOM) = _NET_WM_STATE_ABOVE, _NET_WM_STATE_STICKY
`,
			want: x11WindowInfo{
				PID:     2468,
				WMClass: "firefox",
				Title:   "Picture-in-Picture",
				Above:   true,
			},
			wantPiP: true,
		},
		{
			name: "normal maximized window",
			raw: `_NET_WM_PID(CARDINAL) = 1357
WM_CLASS(STRING) = "code", "Code"
_NET_WM_NAME(UTF8_STRING) = "main.go - Visual Studio Code"
_NET_WM_STATE(ATOM) = _NET_WM_STATE_MAXIMIZED_VERT, _NET_WM_STATE_MAXIMIZED_HORZ
`,
			want: x11WindowInfo{
				PID:     1357,
				WMClass: "Code",
				Title:   "main.go - Visual Studio Code",
				Above:   false,
			},
			wantPiP: false,
		},
		{
			name: "above window without pip hint",
			raw: `_NET_WM_PID(CARDINAL) = 999
WM_CLASS(STRING) = "pavucontrol", "Pavucontrol"
WM_NAME(STRING) = "Volume Control"
_NET_WM_STATE(ATOM) = _NET_WM_STATE_ABOVE
`,
			want: x11WindowInfo{
				PID:     999,
				WMClass: "Pavucontrol",
				Title:   "Volume Control",
				Above:   true,
			},
			wantPiP: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseX11WindowProps(tc.raw)
			if got != tc.want {
				t.Fatalf("parseX11WindowProps = %+v, want %+v", got, tc.want)
			}
			if pip := isX11PiP(got); pip != tc.wantPiP {
				t.Fatalf("isX11PiP = %v, want %v", pip, tc.wantPiP)
			}
		})
	}
}
