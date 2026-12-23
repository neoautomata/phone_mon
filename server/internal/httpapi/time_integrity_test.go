package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"phone_mon/server/internal/httpapi"
	"phone_mon/server/internal/model"
)

func TestSeparatePingsAndReportTimeIntegrity(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	postReport := func(batch model.ReportBatch) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(batch)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "kid-cn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Valid initial report is accepted and does NOT record a server_checkin (pings are separate).
	firstBatch := model.ReportBatch{
		BatchID:     "b-1",
		DeviceID:    "kid-time",
		DeviceLabel: "Kid Phone",
		SentAtMs:    nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "a-1",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     nowMs - 10*60*1000,
				EndMs:       nowMs - 2*60*1000,
				Category:    "foreground",
			},
		},
		Heartbeats: []model.Heartbeat{
			{
				TimestampMs: nowMs - 60*1000,
				AppVersion:  "1.0.0",
				AndroidSDK:  35,
				DeviceModel: "Pixel",
			},
		},
	}
	if rec := postReport(firstBatch); rec.Code != http.StatusOK {
		t.Fatalf("initial report failed: %d %s", rec.Code, rec.Body.String())
	}

	_, checkins, err := store.QueryHealth(context.Background(), "kid-time", nowMs-60*60*1000, nowMs+60*60*1000)
	if err != nil {
		t.Fatalf("query health: %v", err)
	}
	if len(checkins) != 1 || checkins[0].Endpoint != "report" || checkins[0].ReceivedAtMs != nowMs {
		t.Fatalf("expected 1 report checkin at server time %d, got %+v", nowMs, checkins)
	}

	// 2. Duplicate retry of b-1 still succeeds as duplicate without false backdate rejection.
	if rec := postReport(firstBatch); rec.Code != http.StatusOK {
		t.Fatalf("duplicate retry failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Ping with > 5 min phone clock drift records check-in at SERVER time AND logs ping_clock_drift.
	driftedPhoneMs := nowMs - 6*60*1000
	pingReq := httptest.NewRequest(
		http.MethodGet,
		"/ingest/v1/ping?device_id=kid-time&phone_time_ms="+strconv.FormatInt(driftedPhoneMs, 10),
		nil,
	)
	pingReq.Header.Set("X-Client-Cert-CN", "kid-cn")
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}
	var pingResp struct {
		ServerTimeMs       int64 `json:"server_time_ms"`
		ClockDriftDetected bool  `json:"clock_drift_detected"`
	}
	if err := json.Unmarshal(pingRec.Body.Bytes(), &pingResp); err != nil {
		t.Fatalf("decode ping resp: %v", err)
	}
	if pingResp.ServerTimeMs != nowMs || !pingResp.ClockDriftDetected {
		t.Fatalf("unexpected ping resp: %+v", pingResp)
	}

	_, checkins, err = store.QueryHealth(context.Background(), "kid-time", nowMs-60*60*1000, nowMs+60*60*1000)
	if err != nil {
		t.Fatalf("query health after ping: %v", err)
	}
	if len(checkins) != 2 {
		t.Fatalf("expected 2 checkins (report + ping) at server time %d, got %+v", nowMs, checkins)
	}
	hasPing := false
	hasReport := false
	for _, ck := range checkins {
		if ck.ReceivedAtMs != nowMs {
			t.Fatalf("expected checkin at server time %d, got %+v", nowMs, ck)
		}
		if ck.Endpoint == "ping" {
			hasPing = true
		}
		if ck.Endpoint == "report" {
			hasReport = true
		}
	}
	if !hasPing || !hasReport {
		t.Fatalf("expected both report and ping checkins, got %+v", checkins)
	}

	// 4. Report with sent_at_ms drifted > 5 min is rejected (409) and logs report_clock_drift.
	if rec := postReport(model.ReportBatch{
		BatchID:  "b-drift",
		DeviceID: "kid-time",
		SentAtMs: nowMs - 6*60*1000,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for drifted sent_at_ms, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Report with future data > 5 min is rejected (409) and logs report_future_data.
	if rec := postReport(model.ReportBatch{
		BatchID:  "b-future",
		DeviceID: "kid-time",
		SentAtMs: nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "a-fut",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     nowMs + 4*60*1000,
				EndMs:       nowMs + 6*60*1000,
				Category:    "foreground",
			},
		},
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for future data, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Report with past data before last_reported_point_ms is rejected (409) and logs report_backdated_data.
	if rec := postReport(model.ReportBatch{
		BatchID:  "b-past",
		DeviceID: "kid-time",
		SentAtMs: nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "a-past",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     nowMs - 30*60*1000,
				EndMs:       nowMs - 20*60*1000,
				Category:    "foreground",
			},
		},
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for backdated data, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify all four audit/tamper events were recorded.
	events, err := store.ListTamperEvents(context.Background(), 20)
	if err != nil {
		t.Fatalf("list tamper events: %v", err)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.EventType] = true
	}
	for _, want := range []string{"ping_clock_drift", "report_clock_drift", "report_future_data", "report_backdated_data"} {
		if !seen[want] {
			t.Fatalf("expected tamper event %q, got %+v", want, events)
		}
	}

	// 7. Media title and artist round-trip through ingest, SQLite, and timeline API.
	nowMs += 5 * 60 * 1000
	mediaBatch := model.ReportBatch{
		BatchID:     "b-media-meta",
		DeviceID:    "kid-time",
		DeviceLabel: "Kid Phone",
		SentAtMs:    nowMs,
		MediaSessions: []model.MediaSession{
			{
				ID:          "m-meta-1",
				PackageName: "com.spotify.music",
				AppLabel:    "Spotify",
				StartMs:     nowMs - 4*60*1000,
				EndMs:       nowMs - 1*60*1000,
				ScreenState: "locked",
				AudioOutput: "earphones_bt",
				MediaTitle:  "Episode 42",
				MediaArtist: "Science Podcast",
			},
		},
	}
	if rec := postReport(mediaBatch); rec.Code != http.StatusOK {
		t.Fatalf("media metadata report failed: %d %s", rec.Code, rec.Body.String())
	}
	tlReq := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=kid-time&start_ms="+strconv.FormatInt(nowMs-60*60*1000, 10)+"&end_ms="+strconv.FormatInt(nowMs+60*60*1000, 10)+"&bucket_minutes=5",
		nil,
	)
	tlRec := httptest.NewRecorder()
	h.ServeHTTP(tlRec, tlReq)
	if tlRec.Code != http.StatusOK {
		t.Fatalf("timeline query failed: %d %s", tlRec.Code, tlRec.Body.String())
	}
	if !bytes.Contains(tlRec.Body.Bytes(), []byte(`"media_title":"Episode 42"`)) ||
		!bytes.Contains(tlRec.Body.Bytes(), []byte(`"media_artist":"Science Podcast"`)) {
		t.Fatalf("expected media_title and media_artist in timeline response, got: %s", tlRec.Body.String())
	}
	if !bytes.Contains(tlRec.Body.Bytes(), []byte(`"tamper_events"`)) {
		t.Fatalf("expected tamper_events in timeline response, got: %s", tlRec.Body.String())
	}

	// 8. Missed check-in detection in timeline (30m gap with 15m interval + 5m leeway -> 1 missed).
	nowMs += 30 * 60 * 1000
	ping2 := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-time", nil)
	ping2.Header.Set("X-Client-Cert-CN", "kid-cn")
	ping2Rec := httptest.NewRecorder()
	h.ServeHTTP(ping2Rec, ping2)
	if ping2Rec.Code != http.StatusOK {
		t.Fatalf("second ping failed: %d", ping2Rec.Code)
	}
	tlMissedReq := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/timeline?device_id=kid-time&start_ms="+strconv.FormatInt(nowMs-60*60*1000, 10)+"&end_ms="+strconv.FormatInt(nowMs+10*60*1000, 10)+"&bucket_minutes=5",
		nil,
	)
	tlMissedRec := httptest.NewRecorder()
	h.ServeHTTP(tlMissedRec, tlMissedReq)
	if tlMissedRec.Code != http.StatusOK {
		t.Fatalf("missed timeline query failed: %d %s", tlMissedRec.Code, tlMissedRec.Body.String())
	}
	if !bytes.Contains(tlMissedRec.Body.Bytes(), []byte(`"missed_checkin":true`)) {
		t.Fatalf("expected missed_checkin in timeline response, got: %s", tlMissedRec.Body.String())
	}

	// 9. Rename device and verify custom label persists across a subsequent report.
	renReq := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/devices/rename",
		bytes.NewReader([]byte(`{"device_id":"kid-time","device_label":"Alex Custom Name"}`)),
	)
	renReq.Header.Set("Content-Type", "application/json")
	renRec := httptest.NewRecorder()
	h.ServeHTTP(renRec, renReq)
	if renRec.Code != http.StatusOK {
		t.Fatalf("rename device failed: %d %s", renRec.Code, renRec.Body.String())
	}
	if rec := postReport(model.ReportBatch{
		BatchID:     "b-after-rename",
		DeviceID:    "kid-time",
		DeviceLabel: "Old Phone Label",
		SentAtMs:    nowMs,
	}); rec.Code != http.StatusOK {
		t.Fatalf("report after rename failed: %d %s", rec.Code, rec.Body.String())
	}
	devListRec := httptest.NewRecorder()
	h.ServeHTTP(devListRec, httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil))
	if !bytes.Contains(devListRec.Body.Bytes(), []byte(`"Alex Custom Name"`)) {
		t.Fatalf("expected renamed label to persist, got: %s", devListRec.Body.String())
	}

	// 10. Delete device removes it and returns 404 on second delete.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/devices?device_id=kid-time", nil)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete device failed: %d %s", delRec.Code, delRec.Body.String())
	}
	delAgainRec := httptest.NewRecorder()
	h.ServeHTTP(delAgainRec, httptest.NewRequest(http.MethodDelete, "/api/v1/devices?device_id=kid-time", nil))
	if delAgainRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing device, got %d", delAgainRec.Code)
	}
}

func TestUnauthenticatedReportDoesNotLogClockDriftOrFutureData(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	postUnsigned := func(batch model.ReportBatch) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(batch)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "unauth-cn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Drifted sent_at_ms without a valid device signature must return 401 before clock-drift auditing.
	driftRec := postUnsigned(model.ReportBatch{
		BatchID:  "b-unauth-drift",
		DeviceID: "kid-unauth",
		SentAtMs: nowMs - 10*60*1000,
	})
	if driftRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned drifted report, got %d: %s", driftRec.Code, driftRec.Body.String())
	}

	// Future session timestamp without a valid device signature must return 401 before future-data auditing.
	futureRec := postUnsigned(model.ReportBatch{
		BatchID:  "b-unauth-future",
		DeviceID: "kid-unauth",
		SentAtMs: nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "a-fut",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     nowMs + 10*60*1000,
				EndMs:       nowMs + 12*60*1000,
				Category:    "foreground",
			},
		},
	})
	if futureRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned future report, got %d: %s", futureRec.Code, futureRec.Body.String())
	}

	events, err := store.ListTamperEvents(context.Background(), 50)
	if err != nil {
		t.Fatalf("list tamper events: %v", err)
	}
	for _, ev := range events {
		if ev.EventType == "report_clock_drift" || ev.EventType == "report_future_data" {
			t.Fatalf("unauthenticated report must not log %q tamper event: %+v", ev.EventType, events)
		}
	}
}

func TestSigClockSkewDetailsAndClientTimeMsAlias(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	sendSignedPing := func(deviceID, tsHeader string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id="+deviceID, nil)
		req.Header.Set("X-Client-Cert-CN", "cn-"+deviceID)
		req.Header.Set("X-PhoneMon-Device-Id", deviceID)
		req.Header.Set("X-PhoneMon-Timestamp", tsHeader)
		req.Header.Set("X-PhoneMon-Seq", "1")
		req.Header.Set("X-PhoneMon-Signature", "AAAA")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Positive drifted timestamp logs exact drift in seconds.
	if rec := sendSignedPing("dev-skew-pos", strconv.FormatInt(nowMs+10*60*1000, 10)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for positive drifted signature, got %d: %s", rec.Code, rec.Body.String())
	}
	posEvents, err := store.ListTamperEventsFiltered(context.Background(), "dev-skew-pos", "sig_clock_skew", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered pos: %v", err)
	}
	wantPos := "signed timestamp drifted 600s from server time (outside allowed skew)"
	if len(posEvents) != 1 || posEvents[0].Details != wantPos {
		t.Fatalf("unexpected positive skew details: %+v, want %q", posEvents, wantPos)
	}

	// math.MinInt64 avoids int64 underflow and keeps the generic skew message.
	if rec := sendSignedPing("dev-skew-min", strconv.FormatInt(math.MinInt64, 10)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for MinInt64 signature timestamp, got %d: %s", rec.Code, rec.Body.String())
	}
	minEvents, err := store.ListTamperEventsFiltered(context.Background(), "dev-skew-min", "sig_clock_skew", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered min: %v", err)
	}
	const wantGeneric = "signed timestamp outside allowed skew"
	if len(minEvents) != 1 || minEvents[0].Details != wantGeneric {
		t.Fatalf("unexpected MinInt64 skew details: %+v, want %q", minEvents, wantGeneric)
	}

	// client_time_ms query parameter acts as an alias for phone_time_ms on /ingest/v1/ping.
	driftedClientMs := nowMs - 7*60*1000
	aliasReq := httptest.NewRequest(
		http.MethodGet,
		"/ingest/v1/ping?device_id=dev-alias&client_time_ms="+strconv.FormatInt(driftedClientMs, 10),
		nil,
	)
	aliasReq.Header.Set("X-Client-Cert-CN", "cn-alias")
	aliasRec := httptest.NewRecorder()
	h.ServeHTTP(aliasRec, aliasReq)
	if aliasRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for client_time_ms ping, got %d: %s", aliasRec.Code, aliasRec.Body.String())
	}
	var aliasResp struct {
		ClockDriftDetected bool `json:"clock_drift_detected"`
	}
	if err := json.Unmarshal(aliasRec.Body.Bytes(), &aliasResp); err != nil {
		t.Fatalf("decode client_time_ms ping response: %v", err)
	}
	if !aliasResp.ClockDriftDetected {
		t.Fatalf("expected clock_drift_detected=true for drifted client_time_ms")
	}
	driftEvents, err := store.ListTamperEventsFiltered(context.Background(), "dev-alias", "ping_clock_drift", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered alias: %v", err)
	}
	if len(driftEvents) != 1 {
		t.Fatalf("expected 1 ping_clock_drift event for client_time_ms, got %+v", driftEvents)
	}

	// Invalid client_time_ms fails with 400.
	badAliasReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=dev-alias&client_time_ms=0", nil)
	badAliasReq.Header.Set("X-Client-Cert-CN", "cn-alias")
	badAliasRec := httptest.NewRecorder()
	h.ServeHTTP(badAliasRec, badAliasReq)
	if badAliasRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-positive client_time_ms, got %d", badAliasRec.Code)
	}
}
