package httpapi_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"phone_mon/server/internal/deviceauth"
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

func TestPingReturnsLastReportedPointMsAfterReport(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1_760_000_600_000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	const deviceID = "win-cursor-test"
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal SPKI: %v", err)
	}
	signB64 := func(payload []byte) string {
		digest := sha256.Sum256(payload)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return base64.StdEncoding.EncodeToString(sig)
	}

	// Start pairing and pair device.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
	}
	var tokResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode token: %v", err)
	}

	pairCanonical := deviceauth.CanonicalPairPayload(deviceID, deviceauth.HashToken(tokResp.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     tokResp.PairingToken,
		DeviceID:         deviceID,
		DeviceLabel:      "Cursor PC",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spki),
		TimestampMs:      nowMs,
		SignatureB64:     signB64(pairCanonical),
		Platform:         "windows",
		DeviceClass:      "desktop",
	})
	if err != nil {
		t.Fatalf("marshal pair request: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", deviceID)
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	// Upload a signed report with newest timestamp = nowMs - 10_000.
	wantCursor := nowMs - 10_000
	batch := model.ReportBatch{
		BatchID:     "cursor-batch-1",
		DeviceID:    deviceID,
		DeviceLabel: "Cursor PC",
		SentAtMs:    nowMs,
		AppSessions: []model.AppSession{{
			ID:          "app-1",
			PackageName: "win.chrome.exe",
			AppLabel:    "Chrome",
			StartMs:     nowMs - 60_000,
			EndMs:       wantCursor,
			Category:    "foreground",
		}},
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	repReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	repReq.Header.Set("Content-Type", "application/json")
	repReq.Header.Set("X-Client-Cert-CN", deviceID)
	repReq.Header.Set("X-PhoneMon-Device-Id", deviceID)
	repReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	repReq.Header.Set("X-PhoneMon-Seq", "1")
	repReq.Header.Set("X-PhoneMon-Signature", signB64(deviceauth.CanonicalRequestPayload("POST", "/ingest/v1/report", deviceID, nowMs, 1, deviceauth.SHA256Hex(raw))))
	repRec := httptest.NewRecorder()
	h.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("report failed: %d %s", repRec.Code, repRec.Body.String())
	}

	// Signed ping must return last_reported_point_ms == wantCursor.
	pingReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id="+deviceID, nil)
	pingReq.Header.Set("X-Client-Cert-CN", deviceID)
	pingReq.Header.Set("X-PhoneMon-Device-Id", deviceID)
	pingReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	pingReq.Header.Set("X-PhoneMon-Seq", "2")
	pingReq.Header.Set("X-PhoneMon-Signature", signB64(deviceauth.CanonicalRequestPayload("GET", "/ingest/v1/ping", deviceID, nowMs, 2, deviceauth.SHA256Hex(nil))))
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}
	var pingBody struct {
		LastReportedPointMs int64 `json:"last_reported_point_ms"`
	}
	if err := json.Unmarshal(pingRec.Body.Bytes(), &pingBody); err != nil {
		t.Fatalf("decode ping: %v", err)
	}
	if pingBody.LastReportedPointMs != wantCursor {
		t.Fatalf("ping last_reported_point_ms = %d, want %d", pingBody.LastReportedPointMs, wantCursor)
	}
}

func TestMultiDeviceTimelineIncludesPerDeviceSwimlanesAndSessionDeviceIDs(t *testing.T) {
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

	postBatch := func(devID string, batch model.ReportBatch) {
		t.Helper()
		raw, err := json.Marshal(batch)
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", devID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("report %s failed: %d %s", devID, rec.Code, rec.Body.String())
		}
	}

	postBatch("pixel-7a", model.ReportBatch{
		BatchID:     "b-pixel",
		DeviceID:    "pixel-7a",
		DeviceLabel: "Pixel 7a",
		SentAtMs:    nowMs,
		AppSessions: []model.AppSession{{
			ID: "a-px", PackageName: "com.whatsapp", AppLabel: "WhatsApp",
			StartMs: nowMs - 120_000, EndMs: nowMs - 60_000, Category: "foreground",
		}},
		MediaSessions: []model.MediaSession{{
			ID: "m-px", PackageName: "com.spotify.music", AppLabel: "Spotify",
			StartMs: nowMs - 120_000, EndMs: nowMs - 60_000, ScreenState: "locked", AudioOutput: "earphones_bt",
		}},
	})
	postBatch("family-pc", model.ReportBatch{
		BatchID:     "b-pc",
		DeviceID:    "family-pc",
		DeviceLabel: "Family PC",
		SentAtMs:    nowMs,
		AppSessions: []model.AppSession{{
			ID: "a-pc", PackageName: "win.chrome.exe", AppLabel: "Chrome",
			StartMs: nowMs - 120_000, EndMs: nowMs - 60_000, Category: "foreground",
		}},
		HotspotSessions: []model.HotspotSession{{
			ID: "h-pc", StartMs: nowMs - 90_000, EndMs: nowMs - 60_000, Source: "interface",
		}},
	})

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=pixel-7a&device_id=family-pc&start_ms="+strconv.FormatInt(nowMs-300_000, 10)+"&end_ms="+strconv.FormatInt(nowMs, 10)+"&bucket_minutes=5",
		nil,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("multi-device timeline failed: %d %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		MediaSessions   []model.MediaSession   `json:"media_sessions"`
		HotspotSessions []model.HotspotSession `json:"hotspot_sessions"`
		DeviceTimelines []struct {
			DeviceID          string `json:"device_id"`
			TotalForegroundMs int64  `json:"total_foreground_ms"`
			TotalHotspotMs    int64  `json:"total_hotspot_ms"`
		} `json:"device_timelines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if len(resp.DeviceTimelines) != 2 {
		t.Fatalf("expected 2 device_timelines, got %+v", resp.DeviceTimelines)
	}
	if len(resp.MediaSessions) != 1 || resp.MediaSessions[0].DeviceID != "pixel-7a" {
		t.Fatalf("expected media session attributed to pixel-7a, got %+v", resp.MediaSessions)
	}
	if len(resp.HotspotSessions) != 1 || resp.HotspotSessions[0].DeviceID != "family-pc" {
		t.Fatalf("expected hotspot session attributed to family-pc, got %+v", resp.HotspotSessions)
	}
}
