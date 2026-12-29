package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"phone_mon/server/internal/aggregate"
	"phone_mon/server/internal/httpapi"
	"phone_mon/server/internal/model"
	"phone_mon/server/internal/storage"
)

func openTestStore(t *testing.T) *storage.SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := storage.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close sqlite: %v", err)
		}
	})
	return store
}

func TestIngestAndDashboardEndToEnd(t *testing.T) {
	store := openTestStore(t)

	fixedNow := time.UnixMilli(1700000600000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/custom-ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return fixedNow },
	})

	// 1. Ping without client cert header must fail with 401.
	req := httptest.NewRequest(http.MethodGet, "/custom-ingest/v1/ping", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cert header, got %d", rec.Code)
	}

	// 2. Ping with client cert header succeeds.
	req = httptest.NewRequest(http.MethodGet, "/custom-ingest/v1/ping", nil)
	req.Header.Set("X-Client-Cert-CN", "kid-phone-cert")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with cert header, got %d", rec.Code)
	}

	// 3. Submit a report batch.
	const base int64 = 1700000000000
	batch := model.ReportBatch{
		BatchID:     "b-100",
		DeviceID:    "kid-pixel",
		DeviceLabel: "Kid Pixel",
		SentAtMs:    base + 600000,
		AppSessions: []model.AppSession{
			{ID: "a1", PackageName: "com.whatsapp", AppLabel: "WhatsApp", StartMs: base, EndMs: base + 300000, Category: "foreground"},
		},
		PipSessions: []model.PipSession{
			{ID: "p1", PipPackage: "com.netflix.mediaclient", PipAppLabel: "Netflix", UnderPackage: "com.whatsapp", UnderAppLabel: "WhatsApp", StartMs: base + 60000, EndMs: base + 240000, Source: "accessibility"},
		},
		MediaSessions: []model.MediaSession{
			{ID: "m1", PackageName: "com.spotify.music", AppLabel: "Spotify", StartMs: base + 300000, EndMs: base + 600000, ScreenState: "locked", AudioOutput: "earphones_bt"},
		},
		Heartbeat: &model.Heartbeat{
			TimestampMs:               base + 600000,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			AppVersion:                "1.0.0",
			AndroidSDK:                35,
			DeviceModel:               "Pixel 7a",
		},
	}
	payload, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}

	postBatch := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/custom-ingest/v1/report", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Client-Cert-CN", "kid-phone-cert")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	w1 := postBatch()
	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200 on first ingest, got %d: %s", w1.Code, w1.Body.String())
	}
	// Duplicate batch must be accepted idempotently.
	w2 := postBatch()
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 on duplicate ingest, got %d", w2.Code)
	}
	if !bytes.Contains(w2.Body.Bytes(), []byte(`"duplicate"`)) {
		t.Fatalf("expected duplicate status, got %s", w2.Body.String())
	}

	// 4. Query devices.
	devReq := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	devRec := httptest.NewRecorder()
	h.ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on devices, got %d", devRec.Code)
	}
	var devResp struct {
		Devices []model.DeviceSummary `json:"devices"`
	}
	if err := json.Unmarshal(devRec.Body.Bytes(), &devResp); err != nil {
		t.Fatalf("decode devices: %v", err)
	}
	if len(devResp.Devices) != 1 || devResp.Devices[0].ClientCertCN != "kid-phone-cert" {
		t.Fatalf("unexpected devices: %+v", devResp.Devices)
	}

	// 5. Query timeline.
	tlReq := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?device_id=kid-pixel&start_ms=1700000000000&end_ms=1700000600000&bucket_minutes=5", nil)
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, tlReq)
	if tlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on timeline, got %d: %s", tlRec.Code, tlRec.Body.String())
	}
	var tl aggregate.TimelineSummary
	if err := json.Unmarshal(tlRec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if tl.TotalForegroundMs != 300000 || tl.TotalPipMs != 180000 || tl.TotalLockedMediaMs != 300000 {
		t.Fatalf("unexpected timeline totals: fg=%d pip=%d locked=%d", tl.TotalForegroundMs, tl.TotalPipMs, tl.TotalLockedMediaMs)
	}
}

func TestDeviceOwnerMismatchReturnsForbidden(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(1700001000000) },
	})

	post := func(batchID, certHeader string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(model.ReportBatch{
			BatchID:  batchID,
			DeviceID: "kid-pixel",
			SentAtMs: 1700001000000,
		})
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", certHeader)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("b-1", "kid-phone-1"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for initial owner, got %d: %s", rec.Code, rec.Body.String())
	}

	spoofRec := post("b-2", "other-phone")
	if spoofRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched owner, got %d: %s", spoofRec.Code, spoofRec.Body.String())
	}
	if !strings.Contains(spoofRec.Body.String(), "client certificate does not own device_id") {
		t.Fatalf("unexpected error body: %s", spoofRec.Body.String())
	}
}

func TestDuplicateCertHeaderReturnsBadRequest(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
	})

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/ingest/v1/ping"},
		{http.MethodPost, "/ingest/v1/report"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Add("X-Client-Cert-CN", "phone-a")
		req.Header.Add("X-Client-Cert-CN", "phone-b")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s: expected 400 for duplicate cert header, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestMethodNotAllowedSetsAllowHeader(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: false,
	})

	cases := []struct {
		method    string
		path      string
		wantAllow string
	}{
		{http.MethodPost, "/ingest/v1/ping", http.MethodGet},
		{http.MethodGet, "/ingest/v1/report", http.MethodPost},
		{http.MethodPost, "/api/v1/devices", "GET, DELETE"},
		{http.MethodGet, "/api/v1/devices/rename", http.MethodPost},
		{http.MethodPost, "/api/v1/timeline", http.MethodGet},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: expected 405, got %d", tc.method, tc.path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != tc.wantAllow {
			t.Fatalf("%s %s: expected Allow=%q, got %q", tc.method, tc.path, tc.wantAllow, got)
		}
	}
}

func TestOversizedReportReturnsPayloadTooLarge(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
	})

	t.Run("oversized first object", func(t *testing.T) {
		body := `{"batch_id":"` + strings.Repeat("a", model.MaxBatchBytes+1024) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", strings.NewReader(body))
		req.Header.Set("X-Client-Cert-CN", "kid-phone-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("oversized trailing payload", func(t *testing.T) {
		body := `{"batch_id":"b-1","device_id":"kid-1","sent_at_ms":1700000300000}` + strings.Repeat(" ", model.MaxBatchBytes+1024) + `{}`
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", strings.NewReader(body))
		req.Header.Set("X-Client-Cert-CN", "kid-phone-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 on oversized trailing payload, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestTimelineRejectsInvalidDeviceID(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
	})

	for _, id := range []string{"bad/id", "bad id", "../etc", strings.Repeat("a", 65)} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?start_ms=1700000000000&end_ms=1700000600000", nil)
		q := req.URL.Query()
		q.Set("device_id", id)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("device_id=%q: expected 400, got %d: %s", id, rec.Code, rec.Body.String())
		}
	}
}

func TestSecurityAndCacheHeaders(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: false,
	})

	const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

	for _, path := range []string{"/ingest/v1/ping", "/api/v1/devices"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
			t.Fatalf("%s: expected CSP %q, got %q", path, wantCSP, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s: expected Cache-Control=no-store, got %q", path, got)
		}
	}
}

func TestClientCertDNNormalization(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(1700001000000) },
	})

	for _, rawDN := range []string{"CN=kid-phone-1,O=Home", "/CN=kid-phone-1"} {
		req := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping", nil)
		req.Header.Set("X-Client-Cert-CN", rawDN)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("DN %q: expected 200, got %d", rawDN, rec.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("DN %q: decode ping: %v", rawDN, err)
		}
		if resp["client_cert_cn"] != "kid-phone-1" {
			t.Fatalf("DN %q: expected normalized CN kid-phone-1, got %q", rawDN, resp["client_cert_cn"])
		}
	}

	// Verify both DN formats map to the same normalized owner in storage.
	post := func(batchID, rawDN string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(model.ReportBatch{
			BatchID:  batchID,
			DeviceID: "kid-dev-dn",
			SentAtMs: 1700001000000,
		})
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", rawDN)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("dn-1", "CN=kid-phone-1,O=Home"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for RFC2253 DN, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := post("dn-2", "/CN=kid-phone-1"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for OpenSSL DN matching same CN, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestProfilesAndCombinedTimelineAPI(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "profiles-api.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	const base int64 = 1700000000000
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(base + 300000) },
	})

	postJSON := func(path, certCN string, payload any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if certCN != "" {
			req.Header.Set("X-Client-Cert-CN", certCN)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Phone uses WhatsApp [0..3m], Tablet uses YouTube [2..5m] -> overlapping union is 5m wall-clock.
	if rec := postJSON("/ingest/v1/report", "alex-phone-cert", model.ReportBatch{
		BatchID: "b-phone", DeviceID: "alex-phone", DeviceLabel: "Alex Phone", SentAtMs: base + 300000,
		AppSessions: []model.AppSession{
			{ID: "a1", PackageName: "com.whatsapp", AppLabel: "WhatsApp", StartMs: base, EndMs: base + 180000, Category: "foreground"},
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("phone ingest failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON("/ingest/v1/report", "alex-tablet-cert", model.ReportBatch{
		BatchID: "b-tablet", DeviceID: "alex-tablet", DeviceLabel: "Alex Tablet", SentAtMs: base + 300000,
		AppSessions: []model.AppSession{
			{ID: "a1", PackageName: "com.google.android.youtube", AppLabel: "YouTube", StartMs: base + 120000, EndMs: base + 300000, Category: "foreground"},
		},
		MediaSessions: []model.MediaSession{
			{ID: "m1", PackageName: "com.spotify.music", AppLabel: "Spotify", StartMs: base + 180000, EndMs: base + 300000, ScreenState: "locked", AudioOutput: "earphones_bt"},
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("tablet ingest failed: %d %s", rec.Code, rec.Body.String())
	}

	// Create profile and assign both devices.
	if rec := postJSON("/api/v1/profiles", "", map[string]string{"profile_id": "alex", "display_name": "Alex"}); rec.Code != http.StatusOK {
		t.Fatalf("create profile failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON("/api/v1/devices/profile", "", map[string]string{"device_id": "alex-phone", "profile_id": "alex"}); rec.Code != http.StatusOK {
		t.Fatalf("assign phone failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON("/api/v1/devices/profile", "", map[string]string{"device_id": "alex-tablet", "profile_id": "alex"}); rec.Code != http.StatusOK {
		t.Fatalf("assign tablet failed: %d %s", rec.Code, rec.Body.String())
	}

	// Query combined timeline for profile alex.
	tlReq := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?profile_id=alex&start_ms=1700000000000&end_ms=1700000300000&bucket_minutes=5", nil)
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, tlReq)
	if tlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on profile timeline, got %d: %s", tlRec.Code, tlRec.Body.String())
	}
	var tl aggregate.TimelineSummary
	if err := json.Unmarshal(tlRec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode profile timeline: %v", err)
	}
	if tl.TotalForegroundMs != 300000 || tl.TotalLockedMediaMs != 120000 || len(tl.AppTotals) != 2 {
		t.Fatalf("unexpected combined timeline: fg=%d locked=%d apps=%+v", tl.TotalForegroundMs, tl.TotalLockedMediaMs, tl.AppTotals)
	}

	// Querying with both device_id and profile_id returns 400.
	bothReq := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?device_id=alex-phone&profile_id=alex&start_ms=1700000000000&end_ms=1700000300000", nil)
	bothRec := httptest.NewRecorder()
	h.ServeHTTP(bothRec, bothReq)
	if bothRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for both device_id and profile_id, got %d", bothRec.Code)
	}

	// Querying unknown profile returns 404.
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?profile_id=unknown&start_ms=1700000000000&end_ms=1700000300000", nil)
	missRec := httptest.NewRecorder()
	h.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown profile, got %d", missRec.Code)
	}

	// Delete profile returns 200.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/profiles?profile_id=alex", nil)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting profile, got %d: %s", delRec.Code, delRec.Body.String())
	}
}

func TestQueuedHeartbeatsAndLiveCheckinsOnTimeline(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "health-api.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000
	nowMs := base + 55*minMs

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Phone was offline for 40m and uploads two queued local heartbeats (one healthy at +15m, one degraded at +55m).
	batch := model.ReportBatch{
		BatchID:     "hb-batch-1",
		DeviceID:    "kid-pixel",
		DeviceLabel: "Kid Pixel",
		SentAtMs:    nowMs,
		Heartbeats: []model.Heartbeat{
			{
				TimestampMs:               base + 15*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				AppVersion:                "1.0.0",
				AndroidSDK:                35,
				DeviceModel:               "Pixel 7a",
				ReportIntervalMinutes:     15,
				Source:                    "periodic",
			},
			{
				TimestampMs:               base + 55*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: false,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				AppVersion:                "1.0.0",
				AndroidSDK:                35,
				DeviceModel:               "Pixel 7a",
				ReportIntervalMinutes:     15,
				Source:                    "sync",
			},
		},
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Cert-CN", "kid-pixel-cn")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on report, got %d: %s", rec.Code, rec.Body.String())
	}

	// Live ping check-in at +56m.
	nowMs = base + 56*minMs
	pingReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pixel", nil)
	pingReq.Header.Set("X-Client-Cert-CN", "kid-pixel-cn")
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on ping, got %d", pingRec.Code)
	}

	tlReq := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=kid-pixel&start_ms=1700000000000&end_ms=1700003600000&bucket_minutes=5",
		nil,
	)
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, tlReq)
	if tlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on timeline, got %d: %s", tlRec.Code, tlRec.Body.String())
	}
	var tl aggregate.TimelineSummary
	if err := json.Unmarshal(tlRec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if tl.TotalHeartbeats != 2 || tl.TotalServerCheckins != 2 {
		t.Fatalf("expected 2 local heartbeats and 2 server checkins (1 report + 1 ping), got hbs=%d checkins=%d",
			tl.TotalHeartbeats, tl.TotalServerCheckins)
	}
	if tl.Buckets[0].Status != "alive" || tl.Buckets[5].Status != "missing" || tl.Buckets[10].Status != "degraded" {
		t.Fatalf("unexpected bucket statuses: b0=%s b5=%s b10=%s",
			tl.Buckets[0].Status, tl.Buckets[5].Status, tl.Buckets[10].Status)
	}
}

func TestHotspotSessionsIngestAndTimeline(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "hotspot-api.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(base + 10*minMs) },
	})

	batch := model.ReportBatch{
		BatchID:     "hs-1",
		DeviceID:    "kid-pixel",
		DeviceLabel: "Kid Pixel",
		SentAtMs:    base + 10*minMs,
		HotspotSessions: []model.HotspotSession{
			{ID: "h1", StartMs: base, EndMs: base + 5*minMs, Source: "notification"},
			{ID: "h2", StartMs: base + 4*minMs, EndMs: base + 8*minMs, Source: "interface"},
		},
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Cert-CN", "kid-pixel-cn")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on hotspot report, got %d: %s", rec.Code, rec.Body.String())
	}

	tlReq := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=kid-pixel&start_ms=1700000000000&end_ms=1700000600000&bucket_minutes=5",
		nil,
	)
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, tlReq)
	if tlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on timeline, got %d: %s", tlRec.Code, tlRec.Body.String())
	}
	var tl aggregate.TimelineSummary
	if err := json.Unmarshal(tlRec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	// Union of [0..5m] and [4..8m] is 8 minutes.
	if tl.TotalHotspotMs != 8*minMs || len(tl.HotspotSessions) != 2 {
		t.Fatalf("unexpected hotspot summary: total=%d sessions=%+v", tl.TotalHotspotMs, tl.HotspotSessions)
	}
	if tl.Buckets[0].HotspotMs != 5*minMs || tl.Buckets[1].HotspotMs != 3*minMs {
		t.Fatalf("unexpected hotspot buckets: b0=%d b1=%d", tl.Buckets[0].HotspotMs, tl.Buckets[1].HotspotMs)
	}
}

func TestCSRFProtectionAndContentType(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
		Now:   func() time.Time { return time.UnixMilli(1700000000000) },
	})

	cases := []struct {
		name        string
		method      string
		path        string
		body        string
		contentType string
		sfs         string
		origin      string
		wantCode    int
	}{
		{
			name:        "cross-site Sec-Fetch-Site rejected on POST",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			sfs:         "cross-site",
			wantCode:    http.StatusForbidden,
		},
		{
			name:     "cross-site Sec-Fetch-Site rejected on DELETE",
			method:   http.MethodDelete,
			path:     "/api/v1/profiles?profile_id=alex",
			sfs:      "cross-site",
			wantCode: http.StatusForbidden,
		},
		{
			name:        "same-site Sec-Fetch-Site rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			sfs:         "same-site",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "mismatched Origin rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "https://evil.example",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "null Origin rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "null",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "non-http Origin scheme rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "ftp://example.com",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "Origin with userinfo rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "http://user@example.com",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "Origin with path rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "http://example.com/path",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "Origin with query rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "http://example.com?q=1",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "Origin with fragment rejected",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json",
			origin:      "http://example.com#frag",
			wantCode:    http.StatusForbidden,
		},
		{
			name:        "text/plain Content-Type rejected with 415",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "text/plain",
			sfs:         "same-origin",
			origin:      "http://example.com",
			wantCode:    http.StatusUnsupportedMediaType,
		},
		{
			name:     "missing Content-Type rejected with 415",
			method:   http.MethodPost,
			path:     "/api/v1/profiles",
			body:     `{"profile_id":"alex","display_name":"Alex"}`,
			sfs:      "same-origin",
			origin:   "http://example.com",
			wantCode: http.StatusUnsupportedMediaType,
		},
		{
			name:        "valid same-origin application/json succeeds",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"alex","display_name":"Alex"}`,
			contentType: "application/json; charset=utf-8",
			sfs:         "same-origin",
			origin:      "http://example.com",
			wantCode:    http.StatusOK,
		},
		{
			name:        "Sec-Fetch-Site none with case-insensitive Origin succeeds",
			method:      http.MethodPost,
			path:        "/api/v1/profiles",
			body:        `{"profile_id":"sam","display_name":"Sam"}`,
			contentType: "application/json",
			sfs:         "none",
			origin:      "http://EXAMPLE.COM",
			wantCode:    http.StatusOK,
		},
		{
			name:     "GET ignores Sec-Fetch-Site",
			method:   http.MethodGet,
			path:     "/api/v1/profiles",
			sfs:      "cross-site",
			wantCode: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.sfs != "" {
				req.Header.Set("Sec-Fetch-Site", tc.sfs)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("expected %d, got %d: %s", tc.wantCode, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestCrossDevicePingReturnsForbidden(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		Now:               func() time.Time { return time.UnixMilli(1700001000000) },
	})

	// Register kid-pixel under kid-phone-1.
	raw, err := json.Marshal(model.ReportBatch{
		BatchID:  "b-owner",
		DeviceID: "kid-pixel",
		SentAtMs: 1700001000000,
	})
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	repReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	repReq.Header.Set("Content-Type", "application/json")
	repReq.Header.Set("X-Client-Cert-CN", "kid-phone-1")
	repRec := httptest.NewRecorder()
	h.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("expected 200 registering owner, got %d: %s", repRec.Code, repRec.Body.String())
	}

	// Owner ping succeeds.
	okReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pixel", nil)
	okReq.Header.Set("X-Client-Cert-CN", "kid-phone-1")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner ping, got %d: %s", okRec.Code, okRec.Body.String())
	}

	// Cross-device ping with a different cert CN returns 403.
	spoofReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pixel", nil)
	spoofReq.Header.Set("X-Client-Cert-CN", "other-phone")
	spoofRec := httptest.NewRecorder()
	h.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-device ping, got %d: %s", spoofRec.Code, spoofRec.Body.String())
	}
	if !strings.Contains(spoofRec.Body.String(), "client certificate does not own device_id") {
		t.Fatalf("unexpected error body: %s", spoofRec.Body.String())
	}
}

func TestControlAndPairingErrorPaths(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: false,
		Now:               func() time.Time { return time.UnixMilli(1700000000000) },
	})

	// 405 Method Not Allowed on control and pairing endpoints.
	methodCases := []struct {
		method    string
		path      string
		wantAllow string
	}{
		{http.MethodGet, "/ingest/v1/pair", http.MethodPost},
		{http.MethodGet, "/api/v1/pairing/start", http.MethodPost},
		{http.MethodPost, "/api/v1/devices/pairing", http.MethodDelete},
		{http.MethodPost, "/api/v1/tamper", http.MethodGet},
		{http.MethodPut, "/api/v1/profiles", "GET, POST, DELETE"},
		{http.MethodGet, "/api/v1/devices/profile", http.MethodPost},
	}
	for _, tc := range methodCases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: expected 405, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Allow"); got != tc.wantAllow {
			t.Fatalf("%s %s: expected Allow=%q, got %q", tc.method, tc.path, tc.wantAllow, got)
		}
	}

	// 400 Bad Request on invalid inputs.
	badCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"profiles invalid JSON", http.MethodPost, "/api/v1/profiles", `{bad`},
		{"profiles trailing JSON", http.MethodPost, "/api/v1/profiles", `{"profile_id":"a","display_name":"A"}{}`},
		{"profiles invalid id", http.MethodPost, "/api/v1/profiles", `{"profile_id":"bad/id","display_name":"A"}`},
		{"profiles empty name", http.MethodPost, "/api/v1/profiles", `{"profile_id":"ok","display_name":""}`},
		{"profiles delete invalid id", http.MethodDelete, "/api/v1/profiles?profile_id=bad/id", ""},
		{"assign invalid device", http.MethodPost, "/api/v1/devices/profile", `{"device_id":"bad/id","profile_id":"ok"}`},
		{"assign invalid profile", http.MethodPost, "/api/v1/devices/profile", `{"device_id":"ok","profile_id":"bad/id"}`},
		{"pairing start invalid device", http.MethodPost, "/api/v1/pairing/start", `{"device_id":"bad/id"}`},
		{"pairing revoke invalid device", http.MethodDelete, "/api/v1/devices/pairing?device_id=bad/id", ""},
		{"ingest pair invalid device", http.MethodPost, "/ingest/v1/pair", `{"device_id":"bad/id","pairing_token":"tok"}`},
		{"ingest pair missing token", http.MethodPost, "/ingest/v1/pair", `{"device_id":"ok-dev"}`},
		{"ingest pair bad spki base64", http.MethodPost, "/ingest/v1/pair", `{"device_id":"ok-dev","pairing_token":"tok","timestamp_ms":1700000000000,"public_key_spki_b64":"!!!"}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.method == http.MethodPost {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	// 413 Payload Too Large on control and pairing JSON endpoints.
	oversizedControl := `{"profile_id":"a","display_name":"` + strings.Repeat("x", 16*1024+128) + `"}`
	ctrlReq := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(oversizedControl))
	ctrlReq.Header.Set("Content-Type", "application/json")
	ctrlRec := httptest.NewRecorder()
	h.ServeHTTP(ctrlRec, ctrlReq)
	if ctrlRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized profile body, got %d: %s", ctrlRec.Code, ctrlRec.Body.String())
	}

	oversizedPair := `{"device_id":"a","pairing_token":"` + strings.Repeat("x", 64*1024+128) + `"}`
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", strings.NewReader(oversizedPair))
	pairReq.Header.Set("Content-Type", "application/json")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized pair body, got %d: %s", pairRec.Code, pairRec.Body.String())
	}
}

type timelineErrStore struct {
	storage.Store
}

func (s timelineErrStore) QueryDeviceTimelineData(_ context.Context, _ string, _, _ int64) (storage.TimelineData, error) {
	return storage.TimelineData{}, errors.New("timeline db unavailable")
}

func (s timelineErrStore) QueryDevicesTimelineData(_ context.Context, _ []string, _, _ int64) (storage.TimelineData, error) {
	return storage.TimelineData{}, errors.New("multi-device timeline db unavailable")
}

func (s timelineErrStore) QueryProfileTimelineData(_ context.Context, _ string, _, _ int64) (storage.TimelineData, error) {
	return storage.TimelineData{}, errors.New("profile timeline db unavailable")
}

func (s timelineErrStore) Ping(_ context.Context) error {
	return errors.New("db ping failed")
}

func TestTimelineHealthQueryErrorMessage(t *testing.T) {
	baseStore := openTestStore(t)
	if err := baseStore.UpsertProfile(context.Background(), "alex", "Alex", 1700000000000); err != nil {
		t.Fatalf("upsert profile: %v", err)
	}
	h := httpapi.NewHandler(httpapi.Config{
		Store: timelineErrStore{Store: baseStore},
	})

	for _, query := range []string{
		"device_id=kid-1&start_ms=1700000000000&end_ms=1700000600000",
		"device_id=kid-1&device_id=kid-2&start_ms=1700000000000&end_ms=1700000600000",
		"profile_id=alex&start_ms=1700000000000&end_ms=1700000600000",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timeline?"+query, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: expected 500, got %d: %s", query, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "server failed to query timeline data") {
			t.Fatalf("%s: expected timeline query error message, got %s", query, rec.Body.String())
		}
	}
}

func TestStartUnlockErrorMethodAndCSRFPaths(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
		Now:   func() time.Time { return time.UnixMilli(1700000000000) },
	})

	// 1. Wrong method returns 405 with Allow: POST.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/unlock/start", nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /api/v1/unlock/start, got %d: %s", getRec.Code, getRec.Body.String())
	}
	if got := getRec.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("expected Allow=POST, got %q", got)
	}

	// 2. CSRF protection rejects cross-site Sec-Fetch-Site and malformed Origin with 403.
	sfsReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(`{"device_id":"kid-1"}`))
	sfsReq.Header.Set("Content-Type", "application/json")
	sfsReq.Header.Set("Sec-Fetch-Site", "cross-site")
	sfsRec := httptest.NewRecorder()
	h.ServeHTTP(sfsRec, sfsReq)
	if sfsRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site unlock start, got %d: %s", sfsRec.Code, sfsRec.Body.String())
	}

	originReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(`{"device_id":"kid-1"}`))
	originReq.Header.Set("Content-Type", "application/json")
	originReq.Header.Set("Origin", "https://evil.example")
	originRec := httptest.NewRecorder()
	h.ServeHTTP(originRec, originReq)
	if originRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Origin on unlock start, got %d: %s", originRec.Code, originRec.Body.String())
	}

	// 3. Unsupported Content-Type returns 415.
	ctReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(`{"device_id":"kid-1"}`))
	ctReq.Header.Set("Content-Type", "text/plain")
	ctRec := httptest.NewRecorder()
	h.ServeHTTP(ctRec, ctReq)
	if ctRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain unlock start, got %d: %s", ctRec.Code, ctRec.Body.String())
	}

	// 4. Invalid JSON and invalid device_id return 400.
	for _, body := range []string{`{bad`, `{"device_id":"bad/id"}`, `{"unknown":1}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: expected 400, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	// 5. Oversized body returns 413.
	oversized := `{"device_id":"` + strings.Repeat("a", 16*1024+128) + `"}`
	bigReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(oversized))
	bigReq.Header.Set("Content-Type", "application/json")
	bigRec := httptest.NewRecorder()
	h.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized unlock start, got %d: %s", bigRec.Code, bigRec.Body.String())
	}

	// 6. Store failure returns 500.
	closedStore, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := closedStore.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	errHandler := httpapi.NewHandler(httpapi.Config{
		Store: closedStore,
		Now:   func() time.Time { return time.UnixMilli(1700000000000) },
	})
	errReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", strings.NewReader(`{"device_id":"kid-1"}`))
	errReq.Header.Set("Content-Type", "application/json")
	errRec := httptest.NewRecorder()
	errHandler.ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on unlock key load failure, got %d: %s", errRec.Code, errRec.Body.String())
	}
}

func TestDevicesDeleteRenameAndTamperFilterAPI(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Seed a device.
	batch := model.ReportBatch{
		BatchID:     "b-api-1",
		DeviceID:    "dev-api-1",
		DeviceLabel: "Old Name",
		SentAtMs:    nowMs,
	}
	if _, err := store.SaveBatch(context.Background(), batch, "cn-api", nowMs); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	// Rename: 400 invalid ID, 400 empty label, 404 unknown device, 200 success.
	for _, body := range []string{
		`{"device_id":"bad/id","device_label":"Valid"}`,
		`{"device_id":"dev-api-1","device_label":"   "}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/rename", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("rename %s: got %d, want 400", body, rec.Code)
		}
	}
	renNotFound := httptest.NewRequest(http.MethodPost, "/api/v1/devices/rename", strings.NewReader(`{"device_id":"missing","device_label":"Valid"}`))
	renNotFound.Header.Set("Content-Type", "application/json")
	renNotFoundRec := httptest.NewRecorder()
	h.ServeHTTP(renNotFoundRec, renNotFound)
	if renNotFoundRec.Code != http.StatusNotFound {
		t.Fatalf("rename missing: got %d, want 404", renNotFoundRec.Code)
	}
	renOK := httptest.NewRequest(http.MethodPost, "/api/v1/devices/rename", strings.NewReader(`{"device_id":"dev-api-1","device_label":"New Name"}`))
	renOK.Header.Set("Content-Type", "application/json")
	renOKRec := httptest.NewRecorder()
	h.ServeHTTP(renOKRec, renOK)
	if renOKRec.Code != http.StatusOK || !strings.Contains(renOKRec.Body.String(), `"New Name"`) {
		t.Fatalf("rename ok: got %d %s", renOKRec.Code, renOKRec.Body.String())
	}

	// Tamper filtering: seed 3 events across 2 devices and 2 event types.
	if err := store.RecordTamperEvent(context.Background(), "dev-api-1", "sig_invalid", "d1", nowMs); err != nil {
		t.Fatalf("RecordTamperEvent 1: %v", err)
	}
	if err := store.RecordTamperEvent(context.Background(), "dev-api-1", "ping_unsigned", "d2", nowMs+1); err != nil {
		t.Fatalf("RecordTamperEvent 2: %v", err)
	}
	if err := store.RecordTamperEvent(context.Background(), "dev-api-2", "sig_invalid", "d3", nowMs+2); err != nil {
		t.Fatalf("RecordTamperEvent 3: %v", err)
	}

	// Invalid tamper query params return 400.
	for _, q := range []string{"limit=0", "limit=501", "limit=abc", "device_id=bad/id", "event_type=bad/type"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tamper?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("/api/v1/tamper?%s: got %d, want 400", q, rec.Code)
		}
	}

	// Valid filtered queries.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tamper?device_id=dev-api-1&event_type=ping_unsigned&limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered tamper: got %d %s", rec.Code, rec.Body.String())
	}
	var tamperResp struct {
		Events []model.TamperEvent `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tamperResp); err != nil {
		t.Fatalf("decode tamperResp: %v", err)
	}
	if len(tamperResp.Events) != 1 || tamperResp.Events[0].EventType != "ping_unsigned" {
		t.Fatalf("unexpected filtered tamper events: %+v", tamperResp.Events)
	}

	// Delete device: 400 invalid, 404 missing, 200 success.
	delBad := httptest.NewRecorder()
	h.ServeHTTP(delBad, httptest.NewRequest(http.MethodDelete, "/api/v1/devices?device_id=bad/id", nil))
	if delBad.Code != http.StatusBadRequest {
		t.Fatalf("delete bad id: got %d, want 400", delBad.Code)
	}
	delMiss := httptest.NewRecorder()
	h.ServeHTTP(delMiss, httptest.NewRequest(http.MethodDelete, "/api/v1/devices?device_id=missing", nil))
	if delMiss.Code != http.StatusNotFound {
		t.Fatalf("delete missing: got %d, want 404", delMiss.Code)
	}
	delOK := httptest.NewRecorder()
	h.ServeHTTP(delOK, httptest.NewRequest(http.MethodDelete, "/api/v1/devices?device_id=dev-api-1", nil))
	if delOK.Code != http.StatusOK || !strings.Contains(delOK.Body.String(), `"deleted"`) {
		t.Fatalf("delete ok: got %d %s", delOK.Code, delOK.Body.String())
	}
}

func TestCSRFRejectsHTTPOriginOnTLSAndMismatchedReferer(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{Store: store})

	// 1. Over TLS, an http:// Origin matching the host must be rejected.
	reqTLS := httptest.NewRequest(http.MethodPost, "https://dash.local/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"P1"}`))
	reqTLS.TLS = &tls.ConnectionState{}
	reqTLS.Host = "dash.local"
	reqTLS.Header.Set("Content-Type", "application/json")
	reqTLS.Header.Set("Origin", "http://dash.local")
	recTLS := httptest.NewRecorder()
	h.ServeHTTP(recTLS, reqTLS)
	if recTLS.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for http Origin on TLS, got %d", recTLS.Code)
	}

	// 2. When Sec-Fetch-Site and Origin are absent, a cross-origin Referer is rejected.
	reqRefBad := httptest.NewRequest(http.MethodPost, "http://dash.local/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"P1"}`))
	reqRefBad.Host = "dash.local"
	reqRefBad.Header.Set("Content-Type", "application/json")
	reqRefBad.Header.Set("Referer", "http://evil.example/attack")
	recRefBad := httptest.NewRecorder()
	h.ServeHTTP(recRefBad, reqRefBad)
	if recRefBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Referer, got %d", recRefBad.Code)
	}

	// 3. Same-origin Referer without Origin/Sec-Fetch-Site is allowed.
	reqRefOK := httptest.NewRequest(http.MethodPost, "http://dash.local/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"P1"}`))
	reqRefOK.Host = "dash.local"
	reqRefOK.Header.Set("Content-Type", "application/json")
	reqRefOK.Header.Set("Referer", "http://dash.local/index.html")
	recRefOK := httptest.NewRecorder()
	h.ServeHTTP(recRefOK, reqRefOK)
	if recRefOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin Referer, got %d: %s", recRefOK.Code, recRefOK.Body.String())
	}
}

func TestCertMismatchCheckedBeforeClockDriftAndFutureData(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Seed device owned by cn-owner.
	if _, err := store.SaveBatch(context.Background(), model.ReportBatch{
		BatchID: "b-own", DeviceID: "victim-dev", SentAtMs: nowMs,
	}, "cn-owner", nowMs); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	// Attacker with wrong cert sends a drifted report. Server must return 403 and skip report_clock_drift.
	driftedBody, err := json.Marshal(model.ReportBatch{
		BatchID: "b-spoof-drift", DeviceID: "victim-dev", SentAtMs: nowMs - 10*60*1000,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(driftedBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Cert-CN", "cn-attacker")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cert mismatch before clock drift, got %d: %s", rec.Code, rec.Body.String())
	}
	driftEvents, err := store.ListTamperEventsFiltered(context.Background(), "victim-dev", "report_clock_drift", 10)
	if err != nil || len(driftEvents) != 0 {
		t.Fatalf("attacker spoofed report_clock_drift event: %+v err=%v", driftEvents, err)
	}
}

func TestNilStoreFailsClosedAcrossAllRoutes(t *testing.T) {
	h := httpapi.NewHandler(httpapi.Config{
		Store:             nil,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(1700000000000) },
	})

	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string]string
	}{
		{
			name:   "unsigned ping",
			method: http.MethodGet,
			path:   "/ingest/v1/ping?device_id=kid-1",
			headers: map[string]string{
				"X-Client-Cert-CN": "cn-1",
			},
		},
		{
			name:   "signed ping with arbitrary signature",
			method: http.MethodGet,
			path:   "/ingest/v1/ping?device_id=kid-1",
			headers: map[string]string{
				"X-Client-Cert-CN":     "cn-1",
				"X-PhoneMon-Device-Id": "kid-1",
				"X-PhoneMon-Timestamp": "1700000000000",
				"X-PhoneMon-Seq":       "1",
				"X-PhoneMon-Signature": "AAAA",
			},
		},
		{
			name:   "ingest pair",
			method: http.MethodPost,
			path:   "/ingest/v1/pair",
			body:   `{}`,
			headers: map[string]string{
				"X-Client-Cert-CN": "cn-1",
				"Content-Type":     "application/json",
			},
		},
		{
			name:   "ingest report",
			method: http.MethodPost,
			path:   "/ingest/v1/report",
			body:   `{}`,
			headers: map[string]string{
				"X-Client-Cert-CN": "cn-1",
				"Content-Type":     "application/json",
			},
		},
		{name: "devices list", method: http.MethodGet, path: "/api/v1/devices"},
		{name: "devices rename", method: http.MethodPost, path: "/api/v1/devices/rename", body: `{}`, headers: map[string]string{"Content-Type": "application/json"}},
		{name: "devices profile", method: http.MethodPost, path: "/api/v1/devices/profile", body: `{}`, headers: map[string]string{"Content-Type": "application/json"}},
		{name: "devices pairing revoke", method: http.MethodDelete, path: "/api/v1/devices/pairing?device_id=kid-1"},
		{name: "pairing start", method: http.MethodPost, path: "/api/v1/pairing/start"},
		{name: "unlock start", method: http.MethodPost, path: "/api/v1/unlock/start"},
		{name: "tamper list", method: http.MethodGet, path: "/api/v1/tamper"},
		{name: "profiles list", method: http.MethodGet, path: "/api/v1/profiles"},
		{name: "timeline", method: http.MethodGet, path: "/api/v1/timeline?device_id=kid-1&start_ms=0&end_ms=60000"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s: got status %d (%s), want 503", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestTrustedProxiesAllowDenyAndForwardedHTTPS(t *testing.T) {
	store := openTestStore(t)
	trusted := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("100.64.0.0/24"),
	}
	h := httpapi.NewHandler(httpapi.Config{
		Store:          store,
		TrustedProxies: trusted,
		Now:            func() time.Time { return time.UnixMilli(1700000000000) },
	})

	// Untrusted peer IP is rejected with 403 before routing.
	deniedReq := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	deniedReq.RemoteAddr = "198.51.100.10:43210"
	deniedRec := httptest.NewRecorder()
	h.ServeHTTP(deniedRec, deniedReq)
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted proxy, got %d: %s", deniedRec.Code, deniedRec.Body.String())
	}
	if !strings.Contains(deniedRec.Body.String(), `"untrusted proxy"`) {
		t.Fatalf("expected untrusted proxy error body, got %s", deniedRec.Body.String())
	}

	// Allowed peer IP within CIDR passes through.
	allowedReq := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	allowedReq.RemoteAddr = "100.64.0.42:55555"
	allowedRec := httptest.NewRecorder()
	h.ServeHTTP(allowedRec, allowedReq)
	if allowedRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for trusted proxy, got %d: %s", allowedRec.Code, allowedRec.Body.String())
	}

	// When TrustedProxies is set and X-Forwarded-Proto is https, http Origin is rejected.
	httpOriginReq := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"Alex"}`))
	httpOriginReq.RemoteAddr = "127.0.0.1:12345"
	httpOriginReq.Host = "pm.example.test"
	httpOriginReq.Header.Set("Content-Type", "application/json")
	httpOriginReq.Header.Set("X-Forwarded-Proto", "https")
	httpOriginReq.Header.Set("Origin", "http://pm.example.test")
	httpOriginRec := httptest.NewRecorder()
	h.ServeHTTP(httpOriginRec, httpOriginReq)
	if httpOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for http Origin behind X-Forwarded-Proto: https, got %d: %s", httpOriginRec.Code, httpOriginRec.Body.String())
	}

	// Matching https Origin behind X-Forwarded-Proto: https succeeds.
	httpsOriginReq := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"Alex"}`))
	httpsOriginReq.RemoteAddr = "127.0.0.1:12345"
	httpsOriginReq.Host = "pm.example.test"
	httpsOriginReq.Header.Set("Content-Type", "application/json")
	httpsOriginReq.Header.Set("X-Forwarded-Proto", "https")
	httpsOriginReq.Header.Set("Origin", "https://pm.example.test")
	httpsOriginRec := httptest.NewRecorder()
	h.ServeHTTP(httpsOriginRec, httpsOriginReq)
	if httpsOriginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for https Origin behind X-Forwarded-Proto: https, got %d: %s", httpsOriginRec.Code, httpsOriginRec.Body.String())
	}

	// Matching http Referer without Origin/Sec-Fetch-Site is rejected behind X-Forwarded-Proto: https.
	httpRefReq := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(`{"profile_id":"p2","display_name":"Sam"}`))
	httpRefReq.RemoteAddr = "127.0.0.1:12345"
	httpRefReq.Host = "pm.example.test"
	httpRefReq.Header.Set("Content-Type", "application/json")
	httpRefReq.Header.Set("X-Forwarded-Proto", "https")
	httpRefReq.Header.Set("Referer", "http://pm.example.test/dashboard")
	httpRefRec := httptest.NewRecorder()
	h.ServeHTTP(httpRefRec, httpRefReq)
	if httpRefRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for http Referer behind X-Forwarded-Proto: https, got %d: %s", httpRefRec.Code, httpRefRec.Body.String())
	}
}

func TestHealthzEndpoint(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{Store: store})

	// Healthy SQLite store returns 200 {"status":"ok"}.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected /healthz body: %s", rec.Body.String())
	}

	// Non-GET method returns 405.
	postReq := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST /healthz, got %d", postRec.Code)
	}

	// Failing Ping returns 503 {"status":"error"}.
	errHandler := httpapi.NewHandler(httpapi.Config{Store: timelineErrStore{Store: store}})
	errRec := httptest.NewRecorder()
	errHandler.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if errRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on unhealthy /healthz, got %d: %s", errRec.Code, errRec.Body.String())
	}
	if !strings.Contains(errRec.Body.String(), `"status":"error"`) {
		t.Fatalf("unexpected unhealthy /healthz body: %s", errRec.Body.String())
	}

	// Nil store returns 503 {"status":"error"}.
	nilHandler := httpapi.NewHandler(httpapi.Config{})
	nilRec := httptest.NewRecorder()
	nilHandler.ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on nil-store /healthz, got %d: %s", nilRec.Code, nilRec.Body.String())
	}
}

func TestProfileTimelineMarksMissingWhenAssignedDeviceHasNoHeartbeats(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	if err := store.UpsertProfile(ctx, "alex", "Alex", base); err != nil {
		t.Fatalf("upsert profile: %v", err)
	}
	// Device 1 reports a healthy heartbeat covering the window.
	if _, err := store.SaveBatch(ctx, model.ReportBatch{
		BatchID:     "b-dev1",
		DeviceID:    "dev-1",
		DeviceLabel: "Phone 1",
		SentAtMs:    base + 15*minMs,
		Heartbeat: &model.Heartbeat{
			TimestampMs:               base + 15*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			AppVersion:                "1.0.0",
			AndroidSDK:                35,
			DeviceModel:               "Pixel",
			ReportIntervalMinutes:     15,
		},
	}, "cn-1", base+15*minMs); err != nil {
		t.Fatalf("save dev-1 batch: %v", err)
	}
	// Device 2 exists and is assigned to the profile, with zero heartbeats.
	if _, err := store.SaveBatch(ctx, model.ReportBatch{
		BatchID:     "b-dev2",
		DeviceID:    "dev-2",
		DeviceLabel: "Tablet 2",
		SentAtMs:    base,
	}, "cn-2", base); err != nil {
		t.Fatalf("save dev-2 batch: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "dev-1", "alex"); err != nil {
		t.Fatalf("assign dev-1: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "dev-2", "alex"); err != nil {
		t.Fatalf("assign dev-2: %v", err)
	}

	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
		Now:   func() time.Time { return time.UnixMilli(base + 15*minMs) },
	})
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?profile_id=alex&start_ms=1700000000000&end_ms=1700000900000&bucket_minutes=5",
		nil,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var summary aggregate.TimelineSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("decode timeline summary: %v", err)
	}
	if summary.AliveBuckets != 0 || summary.MissingBuckets != 3 {
		t.Fatalf("expected 0 alive and 3 missing buckets when dev-2 has zero heartbeats, got alive=%d missing=%d",
			summary.AliveBuckets, summary.MissingBuckets)
	}
}

func TestVersionEndpoint(t *testing.T) {
	h := httpapi.NewHandler(httpapi.Config{
		Version: "2026.12.20_1932-abc1234",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/version", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode version response: %v", err)
	}
	if payload["version"] != "2026.12.20_1932-abc1234" {
		t.Fatalf("expected version 2026.12.20_1932-abc1234, got %q", payload["version"])
	}

	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/version", nil)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/v1/version, got %d", postRec.Code)
	}

	// With published APK and client releases, /api/v1/version includes per-platform client_versions.
	apkDir := t.TempDir()
	apkPayload := append([]byte{'P', 'K', 0x03, 0x04}, []byte("apk")...)
	if err := os.WriteFile(filepath.Join(apkDir, "phonemon-2026.12.21_0800-1111111.apk"), apkPayload, 0o600); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	updatesDir := t.TempDir()
	linuxDir := filepath.Join(updatesDir, "linux-amd64")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir linuxDir: %v", err)
	}
	binBytes := []byte("linux-agent-binary")
	binHash := fmt.Sprintf("%x", sha256.Sum256(binBytes))
	if err := os.WriteFile(filepath.Join(linuxDir, "phonemon-agentd"), binBytes, 0o755); err != nil {
		t.Fatalf("write agentd: %v", err)
	}
	manifest := `{"version":"2026.12.24_1200-2222222","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd","sha256":"` + binHash + `"}]}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write latest.json: %v", err)
	}
	hWithClients := httpapi.NewHandler(httpapi.Config{
		Version:    "2026.12.29_1000-9999999",
		APKDir:     apkDir,
		UpdatesDir: updatesDir,
	})
	rec2 := httptest.NewRecorder()
	hWithClients.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/version", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with clients, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var fullPayload struct {
		Version        string            `json:"version"`
		ClientVersions map[string]string `json:"client_versions"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &fullPayload); err != nil {
		t.Fatalf("decode full version response: %v", err)
	}
	if fullPayload.Version != "2026.12.29_1000-9999999" ||
		fullPayload.ClientVersions["android"] != "2026.12.21_0800-1111111" ||
		fullPayload.ClientVersions["linux"] != "2026.12.24_1200-2222222" {
		t.Fatalf("unexpected /api/v1/version payload: %+v", fullPayload)
	}
}

func TestIngestAppUpdateEndpoints(t *testing.T) {
	store := openTestStore(t)
	apkDir := t.TempDir()
	apkPayload := append([]byte{'P', 'K', 0x03, 0x04}, []byte("phonemon-apk-payload")...)
	apkName := "phonemon-2026.12.21_0800-abc1234.apk"
	if err := os.WriteFile(filepath.Join(apkDir, apkName), apkPayload, 0o600); err != nil {
		t.Fatalf("write fake apk: %v", err)
	}

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		APKDir:            apkDir,
		Now:               func() time.Time { return time.UnixMilli(1700000600000) },
	})

	// 1. Missing client cert header returns 401.
	req := httptest.NewRequest(http.MethodGet, "/ingest/v1/app/latest", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cert header, got %d", rec.Code)
	}

	// 2. Unpaired device with valid client cert gets latest metadata.
	req = httptest.NewRequest(http.MethodGet, "/ingest/v1/app/latest", nil)
	req.Header.Set("X-Client-Cert-CN", "kid-phone")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /app/latest, got %d: %s", rec.Code, rec.Body.String())
	}
	var meta struct {
		Version   string `json:"version"`
		Filename  string `json:"filename"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if meta.Version != "2026.12.21_0800-abc1234" || meta.Filename != apkName || meta.SizeBytes != int64(len(apkPayload)) || len(meta.SHA256) != 64 {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	// 3. Download streams exact APK bytes and headers.
	dlReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/app/download", nil)
	dlReq.Header.Set("X-Client-Cert-CN", "kid-phone")
	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /app/download, got %d: %s", dlRec.Code, dlRec.Body.String())
	}
	if !bytes.Equal(dlRec.Body.Bytes(), apkPayload) {
		t.Fatalf("downloaded APK bytes mismatch")
	}
	if dlRec.Header().Get("Content-Type") != "application/vnd.android.package-archive" {
		t.Fatalf("unexpected Content-Type: %q", dlRec.Header().Get("Content-Type"))
	}
	if dlRec.Header().Get("X-PhoneMon-APK-Version") != meta.Version {
		t.Fatalf("unexpected X-PhoneMon-APK-Version: %q", dlRec.Header().Get("X-PhoneMon-APK-Version"))
	}
	if dlRec.Header().Get("X-PhoneMon-APK-SHA256") != meta.SHA256 {
		t.Fatalf("unexpected X-PhoneMon-APK-SHA256: %q", dlRec.Header().Get("X-PhoneMon-APK-SHA256"))
	}

	// 4. Empty/unconfigured APK dir returns 404.
	noAPKHandler := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
	})
	nfReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/app/latest", nil)
	nfReq.Header.Set("X-Client-Cert-CN", "kid-phone")
	nfRec := httptest.NewRecorder()
	noAPKHandler.ServeHTTP(nfRec, nfReq)
	if nfRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when apk-dir is empty, got %d", nfRec.Code)
	}

	// 5. POST is rejected with 405.
	postUpdateReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/app/download", nil)
	postUpdateRec := httptest.NewRecorder()
	h.ServeHTTP(postUpdateRec, postUpdateReq)
	if postUpdateRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /app/download, got %d", postUpdateRec.Code)
	}
}

func TestIngestClientUpdateEndpoints(t *testing.T) {
	store := openTestStore(t)
	updatesDir := t.TempDir()

	// Populate linux-amd64 and android subdirectories under updatesDir.
	linuxDir := filepath.Join(updatesDir, "linux-amd64")
	androidDir := filepath.Join(updatesDir, "android")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir linux: %v", err)
	}
	if err := os.MkdirAll(androidDir, 0o700); err != nil {
		t.Fatalf("mkdir android: %v", err)
	}

	agentBytes := []byte("elf-agentd-binary")
	if err := os.WriteFile(filepath.Join(linuxDir, "phonemon-agentd"), agentBytes, 0o600); err != nil {
		t.Fatalf("write agentd: %v", err)
	}
	bundleBytes := []byte("tar-gz-bundle-bytes")
	if err := os.WriteFile(filepath.Join(linuxDir, "phonemon-linux-amd64-2026.12.21_1000-abc1234.tar.gz"), bundleBytes, 0o600); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	manifest := `{"version":"2026.12.21_1000-abc1234","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}],"bundle":{"filename":"phonemon-linux-amd64-2026.12.21_1000-abc1234.tar.gz"}}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	apkBytes := append([]byte{'P', 'K', 0x03, 0x04}, []byte("android-apk")...)
	if err := os.WriteFile(filepath.Join(androidDir, "phonemon-2026.12.21_1000-abc1234.apk"), apkBytes, 0o600); err != nil {
		t.Fatalf("write apk: %v", err)
	}

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		UpdatesDir:        updatesDir,
		Now:               func() time.Time { return time.UnixMilli(1700000600000) },
	})

	// 1. Android /app/latest resolves from <UpdatesDir>/android automatically.
	appReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/app/latest", nil)
	appReq.Header.Set("X-Client-Cert-CN", "kid-phone")
	appRec := httptest.NewRecorder()
	h.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK || !strings.Contains(appRec.Body.String(), "2026.12.21_1000-abc1234") {
		t.Fatalf("expected 200 from UpdatesDir/android, got %d: %s", appRec.Code, appRec.Body.String())
	}

	// 2. Client /latest requires cert header (401).
	unauthReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/client/linux-amd64/latest", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cert header, got %d", unauthRec.Code)
	}

	// 3. Client /latest returns manifest for valid target.
	latReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/client/linux-amd64/latest", nil)
	latReq.Header.Set("X-Client-Cert-CN", "kid-laptop")
	latRec := httptest.NewRecorder()
	h.ServeHTTP(latRec, latReq)
	if latRec.Code != http.StatusOK || !strings.Contains(latRec.Body.String(), "phonemon-agentd") {
		t.Fatalf("expected 200 for linux-amd64 latest, got %d: %s", latRec.Code, latRec.Body.String())
	}

	// 4. Client /download streams exact bytes and headers.
	dlReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/client/linux-amd64/download/phonemon-agentd", nil)
	dlReq.Header.Set("X-Client-Cert-CN", "kid-laptop")
	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || !bytes.Equal(dlRec.Body.Bytes(), agentBytes) {
		t.Fatalf("expected 200 and exact bytes for artifact download, got %d", dlRec.Code)
	}
	if dlRec.Header().Get("X-PhoneMon-Client-Version") != "2026.12.21_1000-abc1234" {
		t.Fatalf("unexpected version header: %q", dlRec.Header().Get("X-PhoneMon-Client-Version"))
	}

	// 5. Invalid target or artifact returns 400.
	badTarget := httptest.NewRequest(http.MethodGet, "/ingest/v1/client/bsd-x86/latest", nil)
	badTarget.Header.Set("X-Client-Cert-CN", "kid-laptop")
	badTargetRec := httptest.NewRecorder()
	h.ServeHTTP(badTargetRec, badTarget)
	if badTargetRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid target, got %d", badTargetRec.Code)
	}

	// 6. Dashboard /api/v1/downloads lists both Android and desktop clients and serves them.
	dashListReq := httptest.NewRequest(http.MethodGet, "/api/v1/downloads", nil)
	dashListRec := httptest.NewRecorder()
	h.ServeHTTP(dashListRec, dashListReq)
	if dashListRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/downloads, got %d: %s", dashListRec.Code, dashListRec.Body.String())
	}
	bodyStr := dashListRec.Body.String()
	if !strings.Contains(bodyStr, `"/api/v1/downloads/android"`) ||
		!strings.Contains(bodyStr, `"/api/v1/downloads/linux-amd64/phonemon-agentd"`) {
		t.Fatalf("unexpected /api/v1/downloads response: %s", bodyStr)
	}

	dashApkReq := httptest.NewRequest(http.MethodGet, "/api/v1/downloads/android", nil)
	dashApkRec := httptest.NewRecorder()
	h.ServeHTTP(dashApkRec, dashApkReq)
	if dashApkRec.Code != http.StatusOK || !bytes.Equal(dashApkRec.Body.Bytes(), apkBytes) {
		t.Fatalf("expected 200 and exact APK bytes for /api/v1/downloads/android, got %d", dashApkRec.Code)
	}

	dashClientReq := httptest.NewRequest(http.MethodGet, "/api/v1/downloads/linux-amd64/phonemon-agentd", nil)
	dashClientRec := httptest.NewRecorder()
	h.ServeHTTP(dashClientRec, dashClientReq)
	if dashClientRec.Code != http.StatusOK || !bytes.Equal(dashClientRec.Body.Bytes(), agentBytes) {
		t.Fatalf("expected 200 and exact bytes for /api/v1/downloads/linux-amd64/phonemon-agentd, got %d", dashClientRec.Code)
	}

	if !strings.Contains(bodyStr, `"/api/v1/downloads/linux-amd64/bundle"`) {
		t.Fatalf("expected /api/v1/downloads to include bundle URL, got: %s", bodyStr)
	}
	dashBundleReq := httptest.NewRequest(http.MethodGet, "/api/v1/downloads/linux-amd64/bundle", nil)
	dashBundleRec := httptest.NewRecorder()
	h.ServeHTTP(dashBundleRec, dashBundleReq)
	if dashBundleRec.Code != http.StatusOK || !bytes.Equal(dashBundleRec.Body.Bytes(), bundleBytes) {
		t.Fatalf("expected 200 and exact bundle bytes for /api/v1/downloads/linux-amd64/bundle, got %d", dashBundleRec.Code)
	}
}

func TestDeviceCheckinModeEndpointAndTimeline(t *testing.T) {
	base := int64(1_700_000_000_000)
	const minMs = 60 * 1000
	nowMs := base + 60*minMs

	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	ctx := context.Background()
	if _, err := store.SaveBatch(ctx, model.ReportBatch{
		BatchID:     "b-boox-1",
		DeviceID:    "boox-1",
		DeviceLabel: "Boox GoColor7_2",
		SentAtMs:    base,
		Heartbeats: []model.Heartbeat{
			{
				TimestampMs:               base,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     15,
			},
		},
	}, "boox-cn", base); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "boox-1", "ping", "boox-cn", base); err != nil {
		t.Fatalf("RecordServerCheckin: %v", err)
	}

	// Enable irregular check-ins via POST /api/v1/devices/checkin-mode.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/checkin-mode", strings.NewReader(`{"device_id":"boox-1","irregular_checkins":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/devices/checkin-mode status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Timeline must report 0 missing buckets and 0 missed check-ins.
	tlURL := "/api/v1/timeline?device_id=boox-1&start_ms=1700000000000&end_ms=1700003600000&bucket_minutes=5"
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, httptest.NewRequest(http.MethodGet, tlURL, nil))
	if tlRec.Code != http.StatusOK {
		t.Fatalf("GET timeline status = %d, body = %s", tlRec.Code, tlRec.Body.String())
	}
	var tl struct {
		MissingBuckets      int `json:"missing_buckets"`
		InactiveBuckets     int `json:"inactive_buckets"`
		TotalMissedCheckins int `json:"total_missed_checkins"`
	}
	if err := json.Unmarshal(tlRec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if tl.MissingBuckets != 0 || tl.InactiveBuckets == 0 || tl.TotalMissedCheckins != 0 {
		t.Fatalf("unexpected irregular timeline summary: %+v", tl)
	}

	// Unknown device returns 404.
	notFoundReq := httptest.NewRequest(http.MethodPost, "/api/v1/devices/checkin-mode", strings.NewReader(`{"device_id":"nope","irregular_checkins":true}`))
	notFoundReq.Header.Set("Content-Type", "application/json")
	notFoundReq.Header.Set("Sec-Fetch-Site", "same-origin")
	notFoundRec := httptest.NewRecorder()
	h.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown device, got %d", notFoundRec.Code)
	}
}

func TestMultiDeviceTimelineEndpoint(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := int64(1700000000000)

	for _, tc := range []struct {
		id    string
		pkg   string
		start int64
		end   int64
	}{
		{"dev-1", "com.one", base, base + 120_000},
		{"dev-2", "com.two", base + 120_000, base + 300_000},
		{"dev-3", "com.three", base, base + 300_000},
	} {
		_, err := store.SaveBatch(ctx, model.ReportBatch{
			BatchID:     "b-" + tc.id,
			DeviceID:    tc.id,
			DeviceLabel: tc.id,
			SentAtMs:    tc.end,
			AppSessions: []model.AppSession{
				{
					ID:          "s-" + tc.id,
					PackageName: tc.pkg,
					AppLabel:    tc.pkg,
					StartMs:     tc.start,
					EndMs:       tc.end,
					Category:    "foreground",
				},
			},
		}, tc.id+"-cn", tc.end)
		if err != nil {
			t.Fatalf("SaveBatch(%s): %v", tc.id, err)
		}
	}

	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
		Now:   func() time.Time { return time.UnixMilli(base + 600_000) },
	})

	// Combine dev-1 and dev-2 without a profile. Exclude dev-3.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=dev-1&device_id=dev-2&start_ms=1700000000000&end_ms=1700000600000&bucket_minutes=5",
		nil,
	)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET multi-device timeline status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var tl struct {
		TotalForegroundMs int64 `json:"total_foreground_ms"`
		AppTotals         []struct {
			PackageName string `json:"package_name"`
			DurationMs  int64  `json:"duration_ms"`
		} `json:"app_totals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tl); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if tl.TotalForegroundMs != 300_000 {
		t.Fatalf("TotalForegroundMs = %d, want 300000", tl.TotalForegroundMs)
	}
	if len(tl.AppTotals) != 2 {
		t.Fatalf("AppTotals = %+v, want 2 apps", tl.AppTotals)
	}

	// Reject combining device_id and profile_id.
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=dev-1&device_id=dev-2&profile_id=alex&start_ms=1700000000000&end_ms=1700000600000",
		nil,
	))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for device_id + profile_id, got %d", badRec.Code)
	}

	// Reject invalid device_id in repeated list.
	invalidRec := httptest.NewRecorder()
	h.ServeHTTP(invalidRec, httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=dev-1&device_id=bad/id&start_ms=1700000000000&end_ms=1700000600000",
		nil,
	))
	if invalidRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid device_id, got %d", invalidRec.Code)
	}

	// Reject more than 64 device_id values.
	var parts []string
	for i := 0; i < 65; i++ {
		parts = append(parts, "device_id=d"+strconv.Itoa(i))
	}
	tooManyRec := httptest.NewRecorder()
	h.ServeHTTP(tooManyRec, httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?"+strings.Join(parts, "&")+"&start_ms=1700000000000&end_ms=1700000600000",
		nil,
	))
	if tooManyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >64 device_ids, got %d", tooManyRec.Code)
	}
}

func TestSharedCertCNUnsignedPrePairingPing(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "shared_cn.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	nowMs := int64(1700000000000)
	ctx := context.Background()

	// Pair Device A under shared-cn.
	if err := store.CreatePairingToken(ctx, "tok-shared-a", "dev-a", nowMs, nowMs+60000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-shared-a", "dev-a", "Device A", "shared-cn", []byte("spki-a"), "fp-a", true, "", nowMs); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}

	// Register unpaired Device B under the same shared-cn.
	if _, err := store.SaveBatch(ctx, model.ReportBatch{
		BatchID:   "batch-dev-b",
		DeviceID:  "dev-b",
		SentAtMs:  nowMs + 1000,
		Heartbeat: &model.Heartbeat{TimestampMs: nowMs + 1000},
	}, "shared-cn", nowMs+1000); err != nil {
		t.Fatalf("SaveBatch dev-b: %v", err)
	}

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs + 2000) },
	})

	// Device B sends unsigned pre-pairing /ping both with explicit device_id and without device_id.
	for _, target := range []string{"/ingest/v1/ping?device_id=dev-b", "/ingest/v1/ping"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Client-Cert-CN", "shared-cn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unsigned pre-pairing ping %s: got %d (%s), want 200", target, rec.Code, rec.Body.String())
		}
	}

	// Device A must have zero ping_unsigned tamper alerts from Device B's pings.
	events, err := store.ListTamperEventsFiltered(ctx, "dev-a", "ping_unsigned", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 ping_unsigned events on dev-a, got %+v", events)
	}

	// Unsigned ping explicitly targeting paired Device A must still return 401 and record ping_unsigned.
	reqA := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=dev-a", nil)
	reqA.Header.Set("X-Client-Cert-CN", "shared-cn")
	recA := httptest.NewRecorder()
	h.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned ping for paired dev-a: got %d, want 401", recA.Code)
	}
	events, err = store.ListTamperEventsFiltered(ctx, "dev-a", "ping_unsigned", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected 1 ping_unsigned event on dev-a, got %+v err=%v", events, err)
	}
}

func TestHealthzHead(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "healthz_head.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	h := httpapi.NewHandler(httpapi.Config{Store: store})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD /healthz: got %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD /healthz body length = %d, want 0", rec.Body.Len())
	}

	nilH := httpapi.NewHandler(httpapi.Config{Store: nil})
	nilRec := httptest.NewRecorder()
	nilH.ServeHTTP(nilRec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("HEAD /healthz (nil store): got %d, want 503", nilRec.Code)
	}
	if nilRec.Body.Len() != 0 {
		t.Fatalf("HEAD /healthz (nil store) body length = %d, want 0", nilRec.Body.Len())
	}
}

func TestDeviceReportIntervalEndpointAndIngestPush(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "interval_api.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	now := time.UnixMilli(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return now },
	})

	// 1. Register an Android device and a Linux desktop device via reports.
	sendReport := func(batchID, devID, platform, devClass, appVer string, interval int) map[string]any {
		t.Helper()
		payload := model.ReportBatch{
			BatchID:     batchID,
			DeviceID:    devID,
			DeviceLabel: devID,
			SentAtMs:    now.UnixMilli(),
			Heartbeat: &model.Heartbeat{
				TimestampMs:           now.UnixMilli(),
				UsageAccessGranted:    true,
				AppVersion:            appVer,
				ReportIntervalMinutes: interval,
				Platform:              platform,
				DeviceClass:           devClass,
				Source:                "periodic",
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal report payload: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "cn-"+devID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("report %s: got %d (%s), want 200", devID, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode report response: %v", err)
		}
		return out
	}

	respPhone := sendReport("b-phone-1", "phone-1", "android", "mobile", "2026.12.24_1000-aaa1111", 15)
	if _, has := respPhone["report_interval_minutes"]; has {
		t.Fatalf("expected no report_interval_minutes before server override, got %+v", respPhone)
	}
	sendReport("b-linux-1", "linux-1", "linux", "desktop", "2026.12.24_1100-bbb2222", 15)

	// 2. Reject 4 minutes for Android (min is 5), accept 5 minutes for Android.
	postInterval := func(devID string, interval int) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{
			"device_id":               devID,
			"report_interval_minutes": interval,
		})
		if err != nil {
			t.Fatalf("marshal report interval request: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/report-interval", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := postInterval("phone-1", 4); rec.Code != http.StatusBadRequest {
		t.Fatalf("android interval=4: got %d (%s), want 400", rec.Code, rec.Body.String())
	}
	if rec := postInterval("phone-1", 5); rec.Code != http.StatusOK {
		t.Fatalf("android interval=5: got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// 3. Reject 0 minutes for Linux, accept 1 minute for Linux.
	if rec := postInterval("linux-1", 0); rec.Code != http.StatusBadRequest {
		t.Fatalf("linux interval=0: got %d (%s), want 400", rec.Code, rec.Body.String())
	}
	if rec := postInterval("linux-1", 1); rec.Code != http.StatusOK {
		t.Fatalf("linux interval=1: got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// 4. Reject missing device with 404.
	if rec := postInterval("unknown-dev", 15); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown device interval: got %d, want 404", rec.Code)
	}

	// 5. Subsequent /report and /ping push report_interval_minutes back to the device.
	now = now.Add(time.Minute)
	respPhone2 := sendReport("b-phone-2", "phone-1", "android", "mobile", "2026.12.24_1000-aaa1111", 5)
	if got := int(respPhone2["report_interval_minutes"].(float64)); got != 5 {
		t.Fatalf("phone report push interval = %d, want 5", got)
	}

	pingReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=linux-1", nil)
	pingReq.Header.Set("X-Client-Cert-CN", "cn-linux-1")
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("linux ping: got %d (%s), want 200", pingRec.Code, pingRec.Body.String())
	}
	var pingOut map[string]any
	if err := json.Unmarshal(pingRec.Body.Bytes(), &pingOut); err != nil {
		t.Fatalf("decode ping response: %v", err)
	}
	if got := int(pingOut["report_interval_minutes"].(float64)); got != 1 {
		t.Fatalf("linux ping push interval = %d, want 1", got)
	}

	// 6. GET /api/v1/devices exposes app_version and report_interval_minutes per device.
	devRec := httptest.NewRecorder()
	h.ServeHTTP(devRec, httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil))
	if devRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/devices: got %d", devRec.Code)
	}
	var devResp struct {
		Devices []model.DeviceSummary `json:"devices"`
	}
	if err := json.Unmarshal(devRec.Body.Bytes(), &devResp); err != nil {
		t.Fatalf("decode devices: %v", err)
	}
	if len(devResp.Devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(devResp.Devices))
	}
	byID := map[string]model.DeviceSummary{}
	for _, d := range devResp.Devices {
		byID[d.DeviceID] = d
	}
	if byID["phone-1"].AppVersion != "2026.12.24_1000-aaa1111" || byID["phone-1"].ReportIntervalMinutes != 5 {
		t.Fatalf("unexpected phone-1 summary: %+v", byID["phone-1"])
	}
	if byID["linux-1"].AppVersion != "2026.12.24_1100-bbb2222" || byID["linux-1"].ReportIntervalMinutes != 1 {
		t.Fatalf("unexpected linux-1 summary: %+v", byID["linux-1"])
	}
}

func TestSetDeviceCheckinModeRejectsInvalidDeviceID(t *testing.T) {
	store := openTestStore(t)
	h := httpapi.NewHandler(httpapi.Config{
		Store: store,
		Now:   func() time.Time { return time.UnixMilli(1700000000000) },
	})

	invalidIDs := []string{
		"",
		"   ",
		"../escape",
		"has space",
		"bad/slash",
		strings.Repeat("a", 65),
	}
	for _, id := range invalidIDs {
		body, err := json.Marshal(map[string]any{
			"device_id":          id,
			"irregular_checkins": true,
		})
		if err != nil {
			t.Fatalf("marshal checkin-mode request: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/checkin-mode", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("device_id=%q: got %d (%s), want 400", id, rec.Code, rec.Body.String())
		}
	}
}

func TestValidateSameOriginRefererUserAndForwardedProto(t *testing.T) {
	store := openTestStore(t)
	trustedHandler := httpapi.NewHandler(httpapi.Config{
		Store:          store,
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
	})

	// 1. Reject Referer that contains userinfo.
	for _, ref := range []string{
		"http://user:pass@dash.local/index.html",
		"http://evil.example@dash.local/index.html",
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(`{"profile_id":"p1","display_name":"P1"}`))
		req.RemoteAddr = "127.0.0.1:41234"
		req.Host = "dash.local"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Referer", ref)
		rec := httptest.NewRecorder()
		trustedHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("Referer %q: got %d (%s), want 403", ref, rec.Code, rec.Body.String())
		}
	}

	// 2. Inspect all X-Forwarded-Proto values (multiple headers and comma-separated).
	protoCases := []struct {
		name   string
		protos []string
		origin string
		want   int
	}{
		{
			name:   "multiple headers http then https rejects http origin",
			protos: []string{"http", "https"},
			origin: "http://dash.local",
			want:   http.StatusForbidden,
		},
		{
			name:   "multiple headers http then https accepts https origin",
			protos: []string{"http", "https"},
			origin: "https://dash.local",
			want:   http.StatusOK,
		},
		{
			name:   "comma-separated http and https rejects http origin",
			protos: []string{"http, https"},
			origin: "http://dash.local",
			want:   http.StatusForbidden,
		},
		{
			name:   "comma-separated https and http accepts https origin",
			protos: []string{"https, http"},
			origin: "https://dash.local",
			want:   http.StatusOK,
		},
	}
	for _, tc := range protoCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/profiles", strings.NewReader(`{"profile_id":"p2","display_name":"P2"}`))
			req.RemoteAddr = "127.0.0.1:41234"
			req.Host = "dash.local"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", tc.origin)
			for _, p := range tc.protos {
				req.Header.Add("X-Forwarded-Proto", p)
			}
			rec := httptest.NewRecorder()
			trustedHandler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d (%s), want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}
