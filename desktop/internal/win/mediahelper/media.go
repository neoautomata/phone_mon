// Package mediahelper implements Windows per-user WinRT GSMTC media and audio output tracking.
package mediahelper

import (
	"strings"

	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/uihelper"
)

// Event is one newline-delimited JSON message emitted by `phonemon-winservice.exe media-helper`.
type Event struct {
	Type        string `json:"type"` // "media" or "keepalive"
	TSMs        int64  `json:"ts_ms"`
	Playing     bool   `json:"playing"`
	SourceApp   string `json:"source_app,omitempty"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	AudioOutput string `json:"audio_output,omitempty"`
}

// NormalizeMediaSource converts a WinRT SourceAppUserModelId or exe name into a package_name and label.
func NormalizeMediaSource(sourceApp string) (pkgName, appLabel string) {
	s := strings.TrimSpace(sourceApp)
	if s == "" {
		return "", ""
	}
	// UWP AUMIDs often look like "SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify" or "Chrome".
	if idx := strings.LastIndex(s, "!"); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	if !strings.Contains(strings.ToLower(s), ".exe") {
		if pkg, label := uihelper.NormalizeApp(s + ".exe"); pkg != "" {
			return pkg, label
		}
	}
	return uihelper.NormalizeApp(s)
}

// ApplyEvent feeds one mediahelper Event into eng for accountID and returns the active media package name.
func ApplyEvent(
	accountID string,
	screenLocked bool,
	ev Event,
	eng *tracker.Engine,
	nowMs int64,
	prevPkg string,
) string {
	if eng == nil || accountID == "" || ev.Type != "media" {
		return prevPkg
	}
	if !ev.Playing {
		if prevPkg != "" {
			eng.SetMedia(accountID, tracker.MediaKey{PackageName: prevPkg}, false, nowMs)
		}
		return ""
	}
	pkg, label := NormalizeMediaSource(ev.SourceApp)
	if pkg == "" {
		pkg = "win.media"
		label = "Windows Media"
	}
	if prevPkg != "" && prevPkg != pkg {
		eng.SetMedia(accountID, tracker.MediaKey{PackageName: prevPkg}, false, nowMs)
	}
	screenState := "screen_on"
	if screenLocked {
		screenState = "locked"
	}
	audioOut := strings.TrimSpace(ev.AudioOutput)
	if audioOut == "" {
		audioOut = "speaker"
	}
	eng.SetMedia(accountID, tracker.MediaKey{
		PackageName: pkg,
		AppLabel:    label,
		ScreenState: screenState,
		AudioOutput: audioOut,
		MediaTitle:  strings.TrimSpace(ev.Title),
		MediaArtist: strings.TrimSpace(ev.Artist),
	}, true, nowMs)
	return pkg
}
