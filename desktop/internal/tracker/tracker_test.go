package tracker

import "testing"

func TestEngineAllowlistAndChunking(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60_000

	eng := NewEngine(map[string]string{
		"1001": "pc-linux-alex",
	})

	// Unlisted parent account (1000) must produce zero telemetry.
	eng.SetScreenActive("1000", true, base)
	eng.SetForeground("1000", "org.mozilla.firefox", "Firefox", base)
	eng.SetHotspot("1000", true, "broadcast", base)
	if snap := eng.FlushAndChunk("pc-linux-parent", base+15*minMs); len(snap.AppSessions) != 0 {
		t.Fatalf("expected zero sessions for unlisted account")
	}

	// Allowlisted child (1001) runs a 30-minute continuous session chunked at +15m and +30m.
	eng.SetScreenActive("1001", true, base)
	eng.SetForeground("1001", "org.mozilla.firefox", "Firefox", base)
	eng.SetMedia("1001", MediaKey{
		PackageName: "com.spotify.Client",
		AppLabel:    "Spotify",
		ScreenState: "screen_on",
		AudioOutput: "earphones_bt",
		MediaTitle:  "Track 1",
		MediaArtist: "Artist 1",
	}, true, base)

	snap1 := eng.FlushAndChunk("pc-linux-alex", base+15*minMs)
	if len(snap1.AppSessions) != 2 || len(snap1.MediaSessions) != 1 {
		t.Fatalf("snap1 = %+v, want 2 app sessions and 1 media session", snap1)
	}
	for _, s := range snap1.AppSessions {
		if s.StartMs != base || s.EndMs != base+15*minMs {
			t.Fatalf("unexpected chunk 1 bounds: %+v", s)
		}
	}

	snap2 := eng.FlushAndChunk("pc-linux-alex", base+30*minMs)
	if len(snap2.AppSessions) != 2 || len(snap2.MediaSessions) != 1 {
		t.Fatalf("snap2 = %+v, want 2 app sessions and 1 media session", snap2)
	}
	for _, s := range snap2.AppSessions {
		if s.StartMs != base+15*minMs || s.EndMs != base+30*minMs {
			t.Fatalf("unexpected chunk 2 bounds: %+v", s)
		}
	}

	// Closing session stops further chunks.
	eng.CloseUserSession("1001", base+35*minMs)
	snap3 := eng.FlushAndChunk("pc-linux-alex", base+50*minMs)
	if len(snap3.AppSessions) != 2 || snap3.AppSessions[0].EndMs != base+35*minMs {
		t.Fatalf("snap3 after close = %+v", snap3)
	}
	snap4 := eng.FlushAndChunk("pc-linux-alex", base+65*minMs)
	if len(snap4.AppSessions) != 0 || len(snap4.MediaSessions) != 0 {
		t.Fatalf("expected empty snap4 after close, got %+v", snap4)
	}
}
