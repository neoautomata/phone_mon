//go:build linux

package daemon

import "testing"

func TestParseGdbusIdleMs(t *testing.T) {
	tests := []struct {
		in   string
		want int64
		ok   bool
	}{
		{in: "(uint64 42500,)\n", want: 42500, ok: true},
		{in: "(uint32 300000,)", want: 300000, ok: true},
		{in: "(0,)", want: 0, ok: true},
		{in: "", want: 0, ok: false},
		{in: "(uint64 -5,)", want: 0, ok: false},
		{in: "Error: org.freedesktop.DBus.Error.ServiceUnknown", want: 0, ok: false},
	}
	for _, tc := range tests {
		got, ok := parseGdbusIdleMs(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseGdbusIdleMs(%q) = (%d, %v), want (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
