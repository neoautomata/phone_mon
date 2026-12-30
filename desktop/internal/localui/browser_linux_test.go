//go:build linux

package localui

import "testing"

func TestOpenBrowserRejectsNonLoopbackURLs(t *testing.T) {
	badURLs := []string{
		"",
		"https://example.com",
		"http://localhost:8080/?t=abc",
		"http://127.0.0.1.evil.com:8080/",
		"file:///etc/passwd",
		"javascript:alert(1)",
	}
	for _, u := range badURLs {
		if err := OpenBrowser(u); err == nil {
			t.Errorf("OpenBrowser(%q) succeeded, want non-loopback rejection", u)
		}
	}
}
