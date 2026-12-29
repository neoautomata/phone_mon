package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	_ "modernc.org/sqlite"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/wire"
)

type scriptedTransport struct {
	pingResp wire.PingResponse
	onUpload func(batch wire.ReportBatch) (wire.ReportResponse, error)
	batches  []wire.ReportBatch
}

func (s *scriptedTransport) Ping(_ context.Context, _ string, _ uint64, _ crypto.Signer) (wire.PingResponse, error) {
	return s.pingResp, nil
}

func (s *scriptedTransport) UploadReport(_ context.Context, batch wire.ReportBatch, _ uint64, _ crypto.Signer) (wire.ReportResponse, error) {
	s.batches = append(s.batches, batch)
	if s.onUpload != nil {
		return s.onUpload(batch)
	}
	return wire.ReportResponse{Status: "accepted"}, nil
}

func newTestCoordinator(t *testing.T, tr Transport) (*Coordinator, *store.Store, *tracker.Engine, *fakeClock, config.MonitoredUser, crypto.Signer, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agent.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("st.Close: %v", closeErr)
		}
	})

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	user := config.MonitoredUser{
		Username:    "kid",
		AccountID:   "S-1-5-21-1000-1001",
		DeviceID:    "win-kid-held",
		DeviceLabel: "Family PC (kid)",
	}
	cfg := config.Config{
		IngestURL:             "https://pm.example/ingest/v1",
		ReportIntervalMinutes: 5,
		StateDir:              t.TempDir(),
		MonitoredUsers:        []config.MonitoredUser{user},
	}
	clk := &fakeClock{wallMs: 1_760_000_000_000, bootMs: 100_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{user.AccountID: user.DeviceID})
	coord := New(cfg, PlatformInfo{
		AppVersion:  "2026.12.28_0001",
		DeviceModel: "FAMILY-PC",
		Platform:    "windows",
		OSVersion:   "Windows",
	}, clk, eng, st, tr, map[string]crypto.Signer{user.DeviceID: signer})
	return coord, st, eng, clk, user, signer, dbPath
}

func TestHeldRowsRetriedBeforeNewRowsAndRecoveredWhenServerAccepts(t *testing.T) {
	ctx := context.Background()
	reject400 := true
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			if reject400 {
				return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusBadRequest, Body: "schema mismatch"}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, eng, clk, user, signer, _ := newTestCoordinator(t, tr)
	health := HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}

	// Sync 1: Batch 1 gets HTTP 400 -> held (not dropped).
	eng.SetScreenActive(user.AccountID, true, clk.wallMs)
	clk.wallMs += 30_000
	clk.bootMs += 30_000
	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 1: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected HTTP 400 on Sync 1")
	}

	// Sync 2: New rows also get HTTP 400 -> BOTH held, NOTHING dropped!
	clk.wallMs += 30_000
	clk.bootMs += 30_000
	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 2: %v", err)
	}
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected HTTP 400 on Sync 2")
	}
	held, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld: %v", err)
	}
	if len(held.Heartbeats) != 2 || len(held.AppSessions) != 2 {
		t.Fatalf("expected both batches held without dropping, got hb=%d app=%d", len(held.Heartbeats), len(held.AppSessions))
	}

	// Sync 3: Server is upgraded (accepts batches). Held rows upload FIRST, then fresh rows!
	reject400 = false
	tr.batches = nil
	clk.wallMs += 30_000
	clk.bootMs += 30_000
	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 3: %v", err)
	}
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("Sync 3 after server recovery: %v", err)
	}
	if len(tr.batches) != 2 {
		t.Fatalf("expected 2 uploads (held first, then fresh), got %d", len(tr.batches))
	}
	if len(tr.batches[0].Heartbeats) != 2 || len(tr.batches[1].Heartbeats) != 1 {
		t.Fatalf("expected held batch (2 HBs) before fresh batch (1 HB), got %d then %d",
			len(tr.batches[0].Heartbeats), len(tr.batches[1].Heartbeats))
	}
	remaining, maxID, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if maxID != 0 || len(remaining.Alerts) != 0 {
		t.Fatalf("expected empty store and zero quarantine alerts after full recovery, got maxID=%d alerts=%v", maxID, remaining.Alerts)
	}
}

func TestHeldCategoryRescueSavesValidAppsAndDropsOnlyPoisonWhenNewSucceeds(t *testing.T) {
	ctx := context.Background()
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			for _, p := range batch.PipSessions {
				if p.Source == "bad_source" {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusBadRequest, Body: "pip_sessions[0]: invalid source"}
				}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, eng, clk, user, signer, _ := newTestCoordinator(t, tr)
	health := HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}

	// Sync 1: Mixed batch with valid app_sessions + heartbeats + one poison PiP row -> held on HTTP 400.
	eng.SetScreenActive(user.AccountID, true, clk.wallMs)
	eng.SetForeground(user.AccountID, "win.chrome.exe", "Google Chrome", clk.wallMs)
	eng.SetPip(user.AccountID, "win.vlc.exe", "VLC", "win.chrome.exe", "Google Chrome", "bad_source", clk.wallMs)
	clk.wallMs += 30_000
	clk.bootMs += 30_000
	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 1: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected HTTP 400 on Sync 1")
	}

	// Sync 2: Close poison PiP, flush clean new rows.
	// Expect: held retry fails -> category rescue saves app_sessions + heartbeats -> new batch succeeds -> poison PiP dropped with alert!
	eng.SetPip(user.AccountID, "", "", "", "", "", clk.wallMs)
	clk.wallMs += 30_000
	clk.bootMs += 30_000
	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 2: %v", err)
	}
	tr.batches = nil
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("Sync 2 should succeed after rescuing valid categories and uploading fresh rows: %v", err)
	}

	rescuedApps := 0
	for _, b := range tr.batches {
		for _, a := range b.AppSessions {
			if a.PackageName == "win.chrome.exe" {
				rescuedApps++
			}
		}
	}
	if rescuedApps < 2 {
		t.Fatalf("expected both held and fresh Chrome sessions to land, got %d", rescuedApps)
	}

	heldAfter, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld: %v", err)
	}
	if heldAfter.HasTelemetry() {
		t.Fatalf("expected unrescued poison PiP dropped once fresh rows succeeded, got %+v", heldAfter)
	}
	freshAfter, _, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if !slices.Contains(freshAfter.Alerts, "batch_quarantined_http_400") {
		t.Fatalf("expected batch_quarantined_http_400 alert recorded, got %v", freshAfter.Alerts)
	}
}

func TestTimestampConflictRescuesInWindowRowsForFutureAndBackdated409(t *testing.T) {
	ctx := context.Background()
	const serverNow int64 = 1_760_000_100_000
	const cursorMs int64 = 1_760_000_050_000

	tr := &scriptedTransport{
		pingResp: wire.PingResponse{
			Status:              "ok",
			ServerTimeMs:        serverNow,
			LastReportedPointMs: cursorMs,
		},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			for _, a := range batch.AppSessions {
				if a.EndMs > serverNow+5*60*1000 {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains future data beyond the 5-minute limit"}
				}
				if a.EndMs < cursorMs {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains past data before the most recently reported point"}
				}
			}
			for _, hb := range batch.Heartbeats {
				if hb.TimestampMs > serverNow+5*60*1000 {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains future data beyond the 5-minute limit"}
				}
				if hb.TimestampMs < cursorMs {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains past data before the most recently reported point"}
				}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	clk.wallMs = serverNow

	// Case 1: Mixed batch with 1 future app session (+24h) + 1 valid current app session.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "future-1", PackageName: "win.chrome.exe", AppLabel: "Chrome", StartMs: serverNow + 86_300_000, EndMs: serverNow + 86_400_000, Category: "foreground"},
			{ID: "valid-1", PackageName: "win.code.exe", AppLabel: "VS Code", StartMs: serverNow - 20_000, EndMs: serverNow - 10_000, Category: "foreground"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry future+valid: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser should rescue valid-1 after filtering future-1: %v", err)
	}
	last := tr.batches[len(tr.batches)-1]
	if len(last.AppSessions) != 1 || last.AppSessions[0].ID != "valid-1" {
		t.Fatalf("expected only valid-1 rescued, got %+v", last.AppSessions)
	}

	// Case 2: Mixed batch with 1 backdated session (< cursorMs) + 1 valid newer session.
	tr.batches = nil
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "old-1", PackageName: "win.chrome.exe", AppLabel: "Chrome", StartMs: cursorMs - 20_000, EndMs: cursorMs - 10_000, Category: "foreground"},
			{ID: "valid-2", PackageName: "win.code.exe", AppLabel: "VS Code", StartMs: cursorMs + 10_000, EndMs: cursorMs + 20_000, Category: "foreground"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry backdated+valid: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser should rescue valid-2 after filtering old-1: %v", err)
	}
	last = tr.batches[len(tr.batches)-1]
	if len(last.AppSessions) != 1 || last.AppSessions[0].ID != "valid-2" {
		t.Fatalf("expected only valid-2 rescued, got %+v", last.AppSessions)
	}
}

func TestRequestLevel409NeverDropsOrHoldsRows(t *testing.T) {
	ctx := context.Background()
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000},
		onUpload: func(_ wire.ReportBatch) (wire.ReportResponse, error) {
			return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "request sequence number repeats or decreases"}
		},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{SessionMonitorOK: true}, nil); err != nil {
		t.Fatalf("FlushAndRecord: %v", err)
	}
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected 409 replay error")
	}
	fresh, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld: %v", err)
	}
	if len(fresh.Heartbeats) != 1 {
		t.Fatalf("expected heartbeat kept fresh (not held or dropped) on sequence replay 409, got %+v", fresh)
	}
}

func TestTamperingHeldFlagBreaksSQLiteSeal(t *testing.T) {
	ctx := context.Background()
	tr := &scriptedTransport{pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000}}
	coord, st, _, _, user, signer, dbPath := newTestCoordinator(t, tr)

	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{SessionMonitorOK: true}, nil); err != nil {
		t.Fatalf("FlushAndRecord: %v", err)
	}

	// Simulate an attacker flipping held=1 directly in SQLite to hide telemetry.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() {
		if closeErr := rawDB.Close(); closeErr != nil {
			t.Errorf("rawDB.Close: %v", closeErr)
		}
	}()
	if _, err := rawDB.Exec(`UPDATE pending_rows SET held = 1 WHERE device_id = ?`, user.DeviceID); err != nil {
		t.Fatalf("tamper held column: %v", err)
	}

	loaded, _, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if !loaded.SealViolated || !slices.Contains(loaded.Alerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected seal violation when held flag is tampered, got SealViolated=%v Alerts=%v", loaded.SealViolated, loaded.Alerts)
	}
}

func TestSyncUserDrainsLargePendingQueueInChunks(t *testing.T) {
	ctx := context.Background()
	const serverNow int64 = 1_760_000_000_000
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: serverNow},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	clk.wallMs = serverNow

	sessions := make([]wire.AppSession, 0, 520)
	for i := 0; i < 520; i++ {
		ts := serverNow - int64(520-i)*1000
		sessions = append(sessions, wire.AppSession{
			ID:          fmt.Sprintf("chunk-sess-%04d", i),
			PackageName: "win.code.exe",
			AppLabel:    "VS Code",
			StartMs:     ts - 500,
			EndMs:       ts,
			Category:    "foreground",
		})
	}
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{AppSessions: sessions}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry 520: %v", err)
	}

	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser chunked: %v", err)
	}
	if len(tr.batches) != 2 {
		t.Fatalf("expected 2 chunked uploads (500 + 20), got %d", len(tr.batches))
	}
	if len(tr.batches[0].AppSessions) != 500 || len(tr.batches[1].AppSessions) != 20 {
		t.Fatalf("unexpected chunk sizes: %d, %d", len(tr.batches[0].AppSessions), len(tr.batches[1].AppSessions))
	}
	if tr.batches[0].AppSessions[0].ID != "chunk-sess-0000" || tr.batches[1].AppSessions[0].ID != "chunk-sess-0500" {
		t.Fatalf("unexpected chunk ordering: first=%s second=%s", tr.batches[0].AppSessions[0].ID, tr.batches[1].AppSessions[0].ID)
	}
	remaining, maxID, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending after chunked drain: %v", err)
	}
	if maxID != 0 || remaining.HasTelemetry() {
		t.Fatalf("expected empty queue after chunked sync, got maxID=%d", maxID)
	}
}

func TestFreshAllOutOfWindow409DoesNotDropHeldRows(t *testing.T) {
	ctx := context.Background()
	const serverNow int64 = 1_760_000_100_000
	const cursorMs int64 = 1_760_000_050_000

	tr := &scriptedTransport{
		pingResp: wire.PingResponse{
			Status:              "ok",
			ServerTimeMs:        serverNow,
			LastReportedPointMs: cursorMs,
		},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			for _, p := range batch.PipSessions {
				if p.Source == "bad_source" {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusBadRequest, Body: "invalid pip source"}
				}
			}
			for _, a := range batch.AppSessions {
				if a.EndMs > serverNow+5*60*1000 {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains future data beyond the 5-minute limit"}
				}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	clk.wallMs = serverNow

	// Seed a held row by uploading a single-category bad PiP session.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		PipSessions: []wire.PipSession{
			{ID: "held-pip-1", PipPackage: "win.vlc.exe", PipAppLabel: "VLC", StartMs: serverNow - 20_000, EndMs: serverNow - 10_000, Source: "bad_source"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry held pip: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected HTTP 400 to hold pip row")
	}

	// Now add ONLY out-of-window fresh rows (future). Rescue drops them without uploading anything.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "future-only", PackageName: "win.chrome.exe", AppLabel: "Chrome", StartMs: serverNow + 86_300_000, EndMs: serverNow + 86_400_000, Category: "foreground"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry future-only: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser with future-only fresh rows: %v", err)
	}

	// Because no fresh upload succeeded (server cursor did NOT advance), the held PiP row must still be retained.
	heldAfter, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld: %v", err)
	}
	if len(heldAfter.PipSessions) != 1 || heldAfter.PipSessions[0].ID != "held-pip-1" {
		t.Fatalf("expected held-pip-1 preserved when fresh rescue made no upload, got %+v", heldAfter.PipSessions)
	}
}

func TestTimestampConflictFiltersBothMinAndMaxBoundsSimultaneously(t *testing.T) {
	ctx := context.Background()
	const serverNow int64 = 1_760_000_100_000
	const cursorMs int64 = 1_760_000_050_000

	tr := &scriptedTransport{
		pingResp: wire.PingResponse{
			Status:              "ok",
			ServerTimeMs:        serverNow,
			LastReportedPointMs: cursorMs,
		},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			for _, a := range batch.AppSessions {
				if a.EndMs < cursorMs {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains past data before the most recently reported point"}
				}
				if a.EndMs > serverNow+5*60*1000 {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "report contains future data beyond the 5-minute limit"}
				}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	clk.wallMs = serverNow

	// Batch contains a backdated row, a future row, and a valid in-window row.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "past-1", PackageName: "win.chrome.exe", AppLabel: "Chrome", StartMs: cursorMs - 20_000, EndMs: cursorMs - 10_000, Category: "foreground"},
			{ID: "valid-mid", PackageName: "win.code.exe", AppLabel: "VS Code", StartMs: cursorMs + 10_000, EndMs: cursorMs + 20_000, Category: "foreground"},
			{ID: "future-1", PackageName: "win.chrome.exe", AppLabel: "Chrome", StartMs: serverNow + 86_300_000, EndMs: serverNow + 86_400_000, Category: "foreground"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry mixed bounds: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser should rescue valid-mid in one pass: %v", err)
	}
	last := tr.batches[len(tr.batches)-1]
	if len(last.AppSessions) != 1 || last.AppSessions[0].ID != "valid-mid" {
		t.Fatalf("expected valid-mid rescued after filtering both bounds, got %+v", last.AppSessions)
	}
}

func TestLastSyncStatusAndClassifyReportError(t *testing.T) {
	ctx := context.Background()
	failSync := false
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000},
		onUpload: func(_ wire.ReportBatch) (wire.ReportResponse, error) {
			if failSync {
				return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusInternalServerError, Body: "boom"}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, _, _, clk, user, _, _ := newTestCoordinator(t, tr)

	ts, ok := coord.LastSyncStatus(user.DeviceID)
	if ts != 0 || ok {
		t.Fatalf("initial LastSyncStatus = (%d, %v), want (0, false)", ts, ok)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser ok: %v", err)
	}
	if len(tr.batches) != 0 {
		t.Fatalf("expected 0 uploaded batches on fresh empty store, got %d: %+v", len(tr.batches), tr.batches)
	}
	ts, ok = coord.LastSyncStatus(user.DeviceID)
	if ts != clk.wallMs || !ok {
		t.Fatalf("LastSyncStatus after success = (%d, %v), want (%d, true)", ts, ok, clk.wallMs)
	}

	failSync = true
	clk.wallMs += 5_000
	clk.bootMs += 5_000
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{SessionMonitorOK: true}, nil); err != nil {
		t.Fatalf("FlushAndRecord: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected SyncUser error on HTTP 500")
	}
	ts, ok = coord.LastSyncStatus(user.DeviceID)
	if ts != clk.wallMs || ok {
		t.Fatalf("LastSyncStatus after failure = (%d, %v), want (%d, false)", ts, ok, clk.wallMs)
	}

	cases := []struct {
		name     string
		err      error
		wantKind rejectionKind
		wantCode int
	}{
		{"non-http", errors.New("network down"), rejectionTransient, 0},
		{"http-400", &syncclient.HTTPError{StatusCode: http.StatusBadRequest, Body: "bad"}, rejectionHoldable, http.StatusBadRequest},
		{"http-422", &syncclient.HTTPError{StatusCode: http.StatusUnprocessableEntity, Body: "invalid"}, rejectionHoldable, http.StatusUnprocessableEntity},
		{"http-409-seq", &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "sequence replay"}, rejectionTransient, http.StatusConflict},
		{"http-409-skew", &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "clock skew"}, rejectionTransient, http.StatusConflict},
		{"http-409-past", &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "past data"}, rejectionBackdated, http.StatusConflict},
		{"http-409-future", &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "future timestamp"}, rejectionFuture, http.StatusConflict},
		{"http-409-other", &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "conflict"}, rejectionOther409, http.StatusConflict},
		{"http-503", &syncclient.HTTPError{StatusCode: http.StatusServiceUnavailable, Body: "busy"}, rejectionTransient, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotKind, gotCode := classifyReportError(tc.err)
			if gotKind != tc.wantKind || gotCode != tc.wantCode {
				t.Fatalf("classifyReportError(%v) = (%v, %d), want (%v, %d)", tc.err, gotKind, gotCode, tc.wantKind, tc.wantCode)
			}
		})
	}
}

func TestEmptyQueueSealViolationUploadsOnceAndReseals(t *testing.T) {
	ctx := context.Background()
	tr := &scriptedTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1_760_000_000_000},
	}
	coord, st, _, _, user, signer, dbPath := newTestCoordinator(t, tr)

	// Run one clean sync so the initial seal exists, then tamper seal_seq=0 offline.
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("initial SyncUser: %v", err)
	}
	if len(tr.batches) != 0 {
		t.Fatalf("expected 0 batches on initial clean sync, got %d", len(tr.batches))
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() {
		if closeErr := rawDB.Close(); closeErr != nil {
			t.Errorf("rawDB.Close: %v", closeErr)
		}
	}()
	if _, err := rawDB.ExecContext(ctx, `UPDATE device_state SET seal_seq = 0, seal_digest = '', seal_sig_b64 = '' WHERE device_id = ?`, user.DeviceID); err != nil {
		t.Fatalf("tamper seal_seq: %v", err)
	}

	// First sync after tamper uploads the alert-only batch once and reseals the empty queue.
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser after tamper: %v", err)
	}
	if len(tr.batches) != 1 {
		t.Fatalf("expected 1 alert-only batch after tamper, got %d", len(tr.batches))
	}
	if !slices.Contains(tr.batches[0].IntegrityAlerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected db_integrity_seal_mismatch alert, got %+v", tr.batches[0].IntegrityAlerts)
	}

	// Second sync must not re-emit the alert because the empty queue was resealed.
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser after reseal: %v", err)
	}
	if len(tr.batches) != 1 {
		t.Fatalf("expected no repeated alert batches after reseal, got %d", len(tr.batches))
	}
	batch, maxID, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending after reseal: %v", err)
	}
	if maxID != 0 || batch.SealViolated {
		t.Fatalf("expected clean resealed store, got maxID=%d SealViolated=%v", maxID, batch.SealViolated)
	}
}

func TestAlertOnlyFreshBatchDoesNotDropHeldTelemetry(t *testing.T) {
	ctx := context.Background()
	const serverNow int64 = 1_760_000_100_000

	tr := &scriptedTransport{
		pingResp: wire.PingResponse{
			Status:       "ok",
			ServerTimeMs: serverNow,
		},
		onUpload: func(batch wire.ReportBatch) (wire.ReportResponse, error) {
			for _, p := range batch.PipSessions {
				if p.Source == "bad_source" {
					return wire.ReportResponse{}, &syncclient.HTTPError{StatusCode: http.StatusBadRequest, Body: "invalid pip source"}
				}
			}
			return wire.ReportResponse{Status: "accepted"}, nil
		},
	}
	coord, st, _, clk, user, signer, _ := newTestCoordinator(t, tr)
	clk.wallMs = serverNow

	// Seed one held PiP row that fails with HTTP 400.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		PipSessions: []wire.PipSession{
			{ID: "held-pip-alert-only", PipPackage: "win.vlc.exe", PipAppLabel: "VLC", StartMs: serverNow - 20_000, EndMs: serverNow - 10_000, Source: "bad_source"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry held pip: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected HTTP 400 to hold pip row")
	}

	// Queue an alert-only fresh row. Uploading it does not advance the server telemetry cursor.
	tr.batches = nil
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{}, nil, []string{"clock_drift_detected"}, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry alert-only: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected SyncUser to return heldErr when only an alert-only batch uploaded")
	}

	if _, ok := coord.LastSyncStatus(user.DeviceID); ok {
		t.Fatalf("expected LastSyncStatus ok=false when held rows remain")
	}
	if len(tr.batches) != 2 {
		t.Fatalf("expected 2 batches (rejected held + accepted alert-only), got %d", len(tr.batches))
	}
	if !slices.Contains(tr.batches[1].IntegrityAlerts, "clock_drift_detected") {
		t.Fatalf("expected alert-only fresh batch uploaded, got %+v", tr.batches[1].IntegrityAlerts)
	}

	heldAfterAlert, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld: %v", err)
	}
	if len(heldAfterAlert.PipSessions) != 1 || heldAfterAlert.PipSessions[0].ID != "held-pip-alert-only" {
		t.Fatalf("expected held-pip-alert-only preserved after alert-only upload, got %+v", heldAfterAlert.PipSessions)
	}
	freshAfterAlert, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld fresh: %v", err)
	}
	if slices.Contains(freshAfterAlert.Alerts, "batch_quarantined_http_400") {
		t.Fatalf("expected no quarantine alert before fresh telemetry lands, got %v", freshAfterAlert.Alerts)
	}

	// Once real fresh telemetry succeeds, the held row is quarantined and dropped.
	if err := st.AppendTelemetry(ctx, user.DeviceID, tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "fresh-valid-1", PackageName: "win.code.exe", AppLabel: "VS Code", StartMs: serverNow - 5_000, EndMs: serverNow - 1_000, Category: "foreground"},
		},
	}, nil, nil, signer, serverNow); err != nil {
		t.Fatalf("AppendTelemetry fresh telemetry: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser after fresh telemetry: %v", err)
	}
	heldAfterTelemetry, _, err := st.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld after telemetry: %v", err)
	}
	if heldAfterTelemetry.HasTelemetry() {
		t.Fatalf("expected held row dropped after fresh telemetry landed, got %+v", heldAfterTelemetry)
	}
	freshAfterTelemetry, _, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending after telemetry: %v", err)
	}
	if !slices.Contains(freshAfterTelemetry.Alerts, "batch_quarantined_http_400") {
		t.Fatalf("expected batch_quarantined_http_400 alert recorded, got %v", freshAfterTelemetry.Alerts)
	}
}
