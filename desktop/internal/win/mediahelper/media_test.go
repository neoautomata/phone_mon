package mediahelper

import (
	"testing"

	"phone_mon/desktop/internal/tracker"
)

func TestNormalizeMediaSourceAndApplyEvent(t *testing.T) {
	const sid = "S-1-5-21-1001"
	const devID = "pc-win-kid"
	eng := tracker.NewEngine(map[string]string{sid: devID})

	t0 := int64(1_700_000_000_000)
	active := ApplyEvent(sid, true, Event{
		Type:        "media",
		TSMs:        t0,
		Playing:     true,
		SourceApp:   "SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify",
		Title:       "Song A",
		Artist:      "Artist 1",
		AudioOutput: "earphones_bt",
	}, eng, t0, "")
	if active != "win.spotify.exe" {
		t.Fatalf("active = %q, want win.spotify.exe", active)
	}

	// Stopping playback closes the media session.
	active = ApplyEvent(sid, true, Event{
		Type:    "media",
		TSMs:    t0 + 30_000,
		Playing: false,
	}, eng, t0+30_000, active)
	if active != "" {
		t.Fatalf("expected empty active after stop, got %q", active)
	}

	snap := eng.FlushAndChunk(devID, t0+60_000)
	if len(snap.MediaSessions) != 1 {
		t.Fatalf("MediaSessions len = %d, want 1", len(snap.MediaSessions))
	}
	m := snap.MediaSessions[0]
	if m.PackageName != "win.spotify.exe" || m.AppLabel != "Spotify" || m.ScreenState != "locked" || m.AudioOutput != "earphones_bt" || m.MediaTitle != "Song A" || m.MediaArtist != "Artist 1" {
		t.Fatalf("unexpected media session: %+v", m)
	}
}

func TestApplyEventSwitchPackageFallbackAndUnlockedScreen(t *testing.T) {
	const sid = "S-1-5-21-1002"
	const devID = "pc-win-kid-2"
	eng := tracker.NewEngine(map[string]string{sid: devID})

	t0 := int64(1_700_000_000_000)

	// Non-media keepalive leaves prevPkg unchanged.
	if got := ApplyEvent(sid, false, Event{Type: "keepalive", TSMs: t0}, eng, t0, "win.prev.exe"); got != "win.prev.exe" {
		t.Fatalf("keepalive changed prevPkg to %q", got)
	}

	// Start playback with empty SourceApp and empty AudioOutput while unlocked.
	active := ApplyEvent(sid, false, Event{
		Type:    "media",
		TSMs:    t0,
		Playing: true,
		Title:   "Stream 1",
	}, eng, t0, "")
	if active != "win.media" {
		t.Fatalf("empty SourceApp active = %q, want win.media", active)
	}

	// Switching to a different app closes the previous media session and opens the new one.
	active = ApplyEvent(sid, false, Event{
		Type:        "media",
		TSMs:        t0 + 20_000,
		Playing:     true,
		SourceApp:   "Chrome",
		Title:       "Video B",
		AudioOutput: "earphones_wired",
	}, eng, t0+20_000, active)
	if active != "win.chrome.exe" {
		t.Fatalf("switched active = %q, want win.chrome.exe", active)
	}

	// Stop the second session.
	active = ApplyEvent(sid, false, Event{
		Type:    "media",
		TSMs:    t0 + 50_000,
		Playing: false,
	}, eng, t0+50_000, active)
	if active != "" {
		t.Fatalf("expected empty active after stop, got %q", active)
	}

	snap := eng.FlushAndChunk(devID, t0+60_000)
	if len(snap.MediaSessions) != 2 {
		t.Fatalf("MediaSessions len = %d, want 2", len(snap.MediaSessions))
	}

	first := snap.MediaSessions[0]
	if first.PackageName != "win.media" || first.AppLabel != "Windows Media" || first.ScreenState != "screen_on" || first.AudioOutput != "speaker" {
		t.Fatalf("unexpected first media session: %+v", first)
	}
	second := snap.MediaSessions[1]
	if second.PackageName != "win.chrome.exe" || second.AppLabel != "Google Chrome" || second.ScreenState != "screen_on" || second.AudioOutput != "earphones_wired" {
		t.Fatalf("unexpected second media session: %+v", second)
	}
}
