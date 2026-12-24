package runner

import (
	"context"
	"database/sql"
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

type fakeClock struct {
	wallMs int64
	bootMs int64
	bootID string
}

func (f *fakeClock) WallNowMs() int64 { return f.wallMs }
func (f *fakeClock) BootNowMs() int64 { return f.bootMs }
func (f *fakeClock) BootID() string   { return f.bootID }

type fakeTransport struct {
	pingResp   wire.PingResponse
	pingErr    error
	uploadResp wire.ReportResponse
	uploadErr  error
	lastBatch  wire.ReportBatch
	uploadCnt  int
	pingCnt    int
}

func (f *fakeTransport) Ping(_ context.Context, _ string, _ uint64, _ crypto.Signer) (wire.PingResponse, error) {
	f.pingCnt++
	return f.pingResp, f.pingErr
}

func (f *fakeTransport) UploadReport(_ context.Context, batch wire.ReportBatch, _ uint64, _ crypto.Signer) (wire.ReportResponse, error) {
	f.uploadCnt++
	f.lastBatch = batch
	return f.uploadResp, f.uploadErr
}

func TestCoordinatorBIOSClockJumpAndQuarantine(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
	}
	cfg := config.Config{
		IngestURL:             "https://pm.example.com/ingest/v1",
		ClientCertPEM:         "/tmp/c.crt",
		ClientKeyPEM:          "/tmp/c.key",
		ReportIntervalMinutes: 15,
		StateDir:              "/tmp/pm",
		MonitoredUsers:        []config.MonitoredUser{user},
	}
	clk := &fakeClock{wallMs: 1700000000000, bootMs: 10_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{"1001": "pc-linux-alex"})
	tr := &fakeTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: 1700000000000, PairedVerified: true},
	}
	coord := New(cfg, PlatformInfo{AppVersion: "0.1.0", DeviceModel: "ThinkPad", Platform: "linux", OSVersion: "Debian testing"}, clk, eng, st, tr, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})

	health := HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}
	eng.SetScreenActive("1001", true, clk.wallMs)
	clk.wallMs += 15 * 60 * 1000
	clk.bootMs += 15 * 60 * 1000
	tr.pingResp.ServerTimeMs = clk.wallMs

	if err := coord.FlushAndRecord(ctx, user, "periodic", health, nil); err != nil {
		t.Fatalf("FlushAndRecord 1: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser 1: %v", err)
	}
	if tr.uploadCnt != 1 || len(tr.lastBatch.AppSessions) != 1 {
		t.Fatalf("unexpected upload 1: cnt=%d apps=%d", tr.uploadCnt, len(tr.lastBatch.AppSessions))
	}

	// Simulate reboot with BIOS clock set backward by 2 hours.
	clk.bootID = "boot-2"
	clk.bootMs = 5_000
	clk.wallMs -= 2 * 60 * 60 * 1000
	if err := coord.FlushAndRecord(ctx, user, "boot", health, nil); err != nil {
		t.Fatalf("FlushAndRecord BIOS jump: %v", err)
	}

	// Server rejects report with 409. Coordinator must quarantine rejected rows so sync recovers.
	tr.uploadErr = &syncclient.HTTPError{StatusCode: http.StatusConflict, Body: "backdated"}
	if err := coord.SyncUser(ctx, user); err == nil {
		t.Fatalf("expected 409 error on SyncUser")
	}
	if len(tr.lastBatch.IntegrityAlerts) == 0 {
		t.Fatalf("expected BIOS clock jump alert in uploaded batch")
	}

	// Pending rows from the 409 batch were quarantined and replaced by a quarantine alert.
	pending, _, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending after quarantine: %v", err)
	}
	if len(pending.Heartbeats) != 0 || len(pending.Alerts) != 1 {
		t.Fatalf("expected quarantined batch cleared with 1 quarantine alert, got %+v", pending)
	}
}

func TestFlushAndRecordPropagatesStoreErrors(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}
	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
	}
	clk := &fakeClock{wallMs: 1700000000000, bootMs: 10_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{"1001": "pc-linux-alex"})
	coord := New(config.Config{ReportIntervalMinutes: 15}, PlatformInfo{}, clk, eng, st, &fakeTransport{}, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})
	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{}, nil); err == nil {
		t.Fatalf("expected FlushAndRecord to propagate LoadClockBaseline error on closed store")
	}
}

func TestFlushAndRecordRejectsNilSigner(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
	}
	clk := &fakeClock{wallMs: 1700000000000, bootMs: 10_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{"1001": "pc-linux-alex"})
	coord := New(config.Config{ReportIntervalMinutes: 15}, PlatformInfo{}, clk, eng, st, &fakeTransport{}, map[string]crypto.Signer{})

	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{}, nil); err == nil {
		t.Fatalf("expected FlushAndRecord to reject nil signer")
	}
}

func TestSyncUserUploadsSealViolationWhenPendingEmpty(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "agent.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
	}
	clk := &fakeClock{wallMs: 1700000000000, bootMs: 10_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{"1001": "pc-linux-alex"})
	tr := &fakeTransport{
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: clk.wallMs, PairedVerified: true},
	}
	coord := New(config.Config{ReportIntervalMinutes: 15}, PlatformInfo{}, clk, eng, st, tr, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})

	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{}, nil); err != nil {
		t.Fatalf("FlushAndRecord: %v", err)
	}

	// Simulate an attacker deleting all pending rows offline so maxRowID == 0 while the seal breaks.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open rawDB: %v", err)
	}
	defer func() {
		if err := rawDB.Close(); err != nil {
			t.Errorf("rawDB.Close: %v", err)
		}
	}()
	if _, err := rawDB.ExecContext(ctx, `DELETE FROM pending_rows WHERE device_id = ?`, user.DeviceID); err != nil {
		t.Fatalf("delete pending_rows: %v", err)
	}

	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}
	if tr.uploadCnt != 1 {
		t.Fatalf("uploadCnt = %d, want 1", tr.uploadCnt)
	}
	if !slices.Contains(tr.lastBatch.IntegrityAlerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected db_integrity_seal_mismatch alert, got %v", tr.lastBatch.IntegrityAlerts)
	}
}

func TestCoordinatorAdoptsServerReportInterval(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
	}
	cfg := config.Config{
		ReportIntervalMinutes: 15,
		MonitoredUsers:        []config.MonitoredUser{user},
	}
	clk := &fakeClock{wallMs: 1700000000000, bootMs: 10_000, bootID: "boot-1"}
	eng := tracker.NewEngine(map[string]string{"1001": "pc-linux-alex"})
	tr := &fakeTransport{
		pingResp:   wire.PingResponse{Status: "ok", ServerTimeMs: clk.wallMs, PairedVerified: true},
		uploadResp: wire.ReportResponse{Status: "accepted", ReportIntervalMinutes: 1},
	}
	coord := New(cfg, PlatformInfo{AppVersion: "2026.12.24_1400", Platform: "linux"}, clk, eng, st, tr, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})
	var hookDev string
	var hookMin int
	coord.SetIntervalChangedHook(func(deviceID string, minutes int) {
		hookDev = deviceID
		hookMin = minutes
	})

	if got := coord.EffectiveReportInterval(user.DeviceID); got != 15 {
		t.Fatalf("initial EffectiveReportInterval = %d, want 15", got)
	}
	if err := coord.FlushAndRecord(ctx, user, "boot", HealthStatus{SessionMonitorOK: true}, nil); err != nil {
		t.Fatalf("FlushAndRecord: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}
	if got := coord.EffectiveReportInterval(user.DeviceID); got != 1 {
		t.Fatalf("updated EffectiveReportInterval = %d, want 1", got)
	}
	if hookDev != user.DeviceID || hookMin != 1 {
		t.Fatalf("hook got (%q, %d), want (%q, 1)", hookDev, hookMin, user.DeviceID)
	}

	// Subsequent heartbeats report the updated interval, and a restarted Coordinator loads it from store.
	clk.wallMs += 60_000
	clk.bootMs += 60_000
	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.FlushAndRecord(ctx, user, "periodic", HealthStatus{SessionMonitorOK: true}, nil); err != nil {
		t.Fatalf("FlushAndRecord 2: %v", err)
	}
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser 2: %v", err)
	}
	if len(tr.lastBatch.Heartbeats) == 0 || tr.lastBatch.Heartbeats[0].ReportIntervalMinutes != 1 {
		t.Fatalf("expected heartbeat with interval 1, got %+v", tr.lastBatch.Heartbeats)
	}

	coord2 := New(cfg, PlatformInfo{AppVersion: "2026.12.24_1400", Platform: "linux"}, clk, eng, st, tr, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})
	if got := coord2.EffectiveReportInterval(user.DeviceID); got != 1 {
		t.Fatalf("restarted Coordinator EffectiveReportInterval = %d, want 1", got)
	}
}
