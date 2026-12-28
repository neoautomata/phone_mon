package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"phone_mon/server/internal/httpapi"
	"phone_mon/server/internal/model"
)

func TestIngestReportAcceptsFullDesktopWindowsBatch(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1_760_000_600_000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	sources := []string{"boot", "user_login", "periodic", "lock", "unlock", "sleep", "wake", "update", "user_logout", "shutdown"}
	heartbeats := make([]model.Heartbeat, 0, len(sources))
	for i, src := range sources {
		heartbeats = append(heartbeats, model.Heartbeat{
			DeviceID:                  "win-kid-1",
			TimestampMs:               nowMs - int64(len(sources)-i)*10_000,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			AppVersion:                "2026.12.28_0001",
			DeviceModel:               "FAMILY-PC",
			ReportIntervalMinutes:     1,
			Source:                    src,
			DeviceClass:               "desktop",
			Platform:                  "windows",
			OSVersion:                 "Windows",
		})
	}

	batch := model.ReportBatch{
		BatchID:     "win-kid-1-full-contract",
		DeviceID:    "win-kid-1",
		DeviceLabel: "Family PC (kid)",
		SentAtMs:    nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "scr-1",
				PackageName: "system.screen_on",
				AppLabel:    "Screen On",
				StartMs:     nowMs - 120_000,
				EndMs:       nowMs - 60_000,
				Category:    "screen_on",
			},
			{
				ID:          "fg-1",
				PackageName: "win.chrome.exe",
				AppLabel:    "Google Chrome",
				StartMs:     nowMs - 120_000,
				EndMs:       nowMs - 60_000,
				Category:    "foreground",
			},
		},
		PipSessions: []model.PipSession{{
			ID:            "pip-1",
			PipPackage:    "win.vlc.exe",
			PipAppLabel:   "VLC",
			UnderPackage:  "win.chrome.exe",
			UnderAppLabel: "Google Chrome",
			StartMs:       nowMs - 100_000,
			EndMs:         nowMs - 70_000,
			Source:        "accessibility",
		}},
		MediaSessions: []model.MediaSession{{
			ID:          "med-1",
			PackageName: "win.spotify.exe",
			AppLabel:    "Spotify",
			StartMs:     nowMs - 120_000,
			EndMs:       nowMs - 60_000,
			ScreenState: "screen_on",
			AudioOutput: "earphones_bt",
			MediaTitle:  "Track",
			MediaArtist: "Artist",
		}},
		HotspotSessions: []model.HotspotSession{{
			ID:      "hs-1",
			StartMs: nowMs - 90_000,
			EndMs:   nowMs - 60_000,
			Source:  "interface",
		}},
		Heartbeats: heartbeats,
	}

	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Cert-CN", "win-kid-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for full Windows batch, got %d: %s", rec.Code, rec.Body.String())
	}
}
