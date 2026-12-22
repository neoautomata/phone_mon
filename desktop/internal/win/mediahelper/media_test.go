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
