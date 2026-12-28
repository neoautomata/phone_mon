package wire

import "testing"

func TestReportBatchValidate(t *testing.T) {
	base := func() ReportBatch {
		return ReportBatch{
			BatchID:     "win-kid-1-100",
			DeviceID:    "win-kid-1",
			DeviceLabel: "Family PC (kid)",
			SentAtMs:    1_700_000_100_000,
			AppSessions: []AppSession{{
				ID:          "app-1",
				PackageName: "win.chrome.exe",
				AppLabel:    "Google Chrome",
				StartMs:     1_700_000_000_000,
				EndMs:       1_700_000_060_000,
				Category:    "foreground",
			}},
			PipSessions: []PipSession{{
				ID:           "pip-1",
				PipPackage:   "win.vlc.exe",
				PipAppLabel:  "VLC",
				UnderPackage: "win.chrome.exe",
				StartMs:      1_700_000_010_000,
				EndMs:        1_700_000_050_000,
				Source:       "accessibility",
			}},
			MediaSessions: []MediaSession{{
				ID:          "med-1",
				PackageName: "win.spotify.exe",
				AppLabel:    "Spotify",
				StartMs:     1_700_000_000_000,
				EndMs:       1_700_000_060_000,
				ScreenState: "screen_on",
				AudioOutput: "earphones_bt",
			}},
			HotspotSessions: []HotspotSession{{
				ID:      "hs-1",
				StartMs: 1_700_000_000_000,
				EndMs:   1_700_000_060_000,
				Source:  "interface",
			}},
			Heartbeats: []Heartbeat{{
				DeviceID:              "win-kid-1",
				TimestampMs:           1_700_000_060_000,
				ReportIntervalMinutes: 1,
				Source:                "update",
				DeviceClass:           "desktop",
				Platform:              "windows",
				OSVersion:             "Windows",
			}},
		}
	}

	cases := []struct {
		name    string
		mutate  func(*ReportBatch)
		wantErr bool
	}{
		{name: "valid full desktop batch", mutate: func(*ReportBatch) {}},
		{name: "rejects legacy win_topmost pip source", mutate: func(b *ReportBatch) {
			b.PipSessions[0].Source = "win_topmost"
		}, wantErr: true},
		{name: "rejects legacy ics hotspot source", mutate: func(b *ReportBatch) {
			b.HotspotSessions[0].Source = "ics"
		}, wantErr: true},
		{name: "rejects legacy usb_tether hotspot source", mutate: func(b *ReportBatch) {
			b.HotspotSessions[0].Source = "usb_tether"
		}, wantErr: true},
		{name: "rejects unknown heartbeat source", mutate: func(b *ReportBatch) {
			b.Heartbeats[0].Source = "restart"
		}, wantErr: true},
		{name: "accepts all desktop heartbeat sources", mutate: func(b *ReportBatch) {
			sources := []string{"periodic", "boot", "shutdown", "sleep", "wake", "user_login", "user_logout", "lock", "unlock", "update"}
			b.Heartbeats = make([]Heartbeat, 0, len(sources))
			for i, src := range sources {
				b.Heartbeats = append(b.Heartbeats, Heartbeat{
					TimestampMs:           1_700_000_000_000 + int64(i)*1000,
					ReportIntervalMinutes: 1,
					Source:                src,
					DeviceClass:           "desktop",
					Platform:              "windows",
				})
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := base()
			tc.mutate(&b)
			err := b.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected validation error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}
