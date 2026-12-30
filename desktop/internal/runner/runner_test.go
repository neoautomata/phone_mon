package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

	// Pending telemetry rows from the 409 batch were quarantined while preserving the BIOS clock jump alert.
	pending, _, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending after quarantine: %v", err)
	}
	if len(pending.Heartbeats) != 0 || !slices.Contains(pending.Alerts, "batch_quarantined_http_409") || len(pending.Alerts) < 2 {
		t.Fatalf("expected quarantined telemetry cleared while preserving BIOS alert + quarantine alert, got %+v", pending)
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

func TestTrimAlertsDeduplicatesAndRetainsCriticalTamperAlerts(t *testing.T) {
	t.Run("deduplicates while preserving order", func(t *testing.T) {
		in := []string{"poll_a", "poll_b", "poll_a", " ", "db_integrity_seal_mismatch", "poll_b", "poll_c"}
		got := trimAlerts(in, 16)
		want := []string{"poll_a", "poll_b", "db_integrity_seal_mismatch", "poll_c"}
		if !slices.Equal(got, want) {
			t.Fatalf("trimAlerts = %v, want %v", got, want)
		}
	})

	t.Run("repetitive poll alerts cannot evict tamper alerts when capped at 16", func(t *testing.T) {
		critical := []string{
			"db_integrity_seal_mismatch",
			"bios_clock_jump_backward:-7200s",
			"clock_jump_backward:-300s",
			"clock_edit_detected",
			"custom_seal_check_failed",
			"server_clock_drift:900s",
		}
		var in []string
		in = append(in, critical...)
		for i := 0; i < 25; i++ {
			in = append(in, fmt.Sprintf("poll_helper_unavailable_%02d", i))
			in = append(in, "poll_helper_unavailable_dup")
		}

		got := trimAlerts(in, 16)
		if len(got) != 16 {
			t.Fatalf("len(trimAlerts) = %d, want 16", len(got))
		}
		for _, wantAlert := range critical {
			if !slices.Contains(got, wantAlert) {
				t.Fatalf("critical alert %q was evicted; got %v", wantAlert, got)
			}
		}
		// Order of critical alerts must stay intact at the front.
		if !slices.Equal(got[:len(critical)], critical) {
			t.Fatalf("critical alert order changed: got %v, want prefix %v", got[:len(critical)], critical)
		}
	})

	t.Run("handles more than maxCount critical alerts and empty bounds", func(t *testing.T) {
		var manyCritical []string
		for i := 0; i < 20; i++ {
			manyCritical = append(manyCritical, fmt.Sprintf("clock_jump_backward:-%ds", i+1))
		}
		got := trimAlerts(manyCritical, 16)
		if len(got) != 16 {
			t.Fatalf("len(trimAlerts) = %d, want 16", len(got))
		}
		if got[0] != "clock_jump_backward:-5s" || got[15] != "clock_jump_backward:-20s" {
			t.Fatalf("unexpected tail of critical alerts: first=%q last=%q", got[0], got[15])
		}
		if got := trimAlerts(nil, 16); got != nil {
			t.Fatalf("trimAlerts(nil, 16) = %v, want nil", got)
		}
		if got := trimAlerts([]string{"a"}, 0); got != nil {
			t.Fatalf("trimAlerts([a], 0) = %v, want nil", got)
		}
	})
}

func TestHandleLifecycleTransitionClosesSessionFlushesAndUploads(t *testing.T) {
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
		pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: clk.wallMs, PairedVerified: true},
	}
	coord := New(cfg, PlatformInfo{AppVersion: "2026.12.24_1400", Platform: "linux"}, clk, eng, st, tr, map[string]crypto.Signer{
		"pc-linux-alex": signer,
	})
	health := HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}

	for _, source := range []string{"shutdown", "sleep", "user_logout"} {
		t.Run(source, func(t *testing.T) {
			eng.SetScreenActive(user.AccountID, true, clk.wallMs)
			eng.SetForeground(user.AccountID, "org.mozilla.firefox", "Firefox", clk.wallMs)

			clk.wallMs += 5 * 60 * 1000
			clk.bootMs += 5 * 60 * 1000
			tr.pingResp.ServerTimeMs = clk.wallMs
			prevUploads := tr.uploadCnt

			if err := coord.HandleLifecycleTransition(ctx, user, source, health); err != nil {
				t.Fatalf("HandleLifecycleTransition(%s): %v", source, err)
			}
			if tr.uploadCnt != prevUploads+1 {
				t.Fatalf("uploadCnt = %d, want %d", tr.uploadCnt, prevUploads+1)
			}
			if len(tr.lastBatch.Heartbeats) != 1 || tr.lastBatch.Heartbeats[0].Source != source {
				t.Fatalf("unexpected heartbeats: %+v", tr.lastBatch.Heartbeats)
			}
			if len(tr.lastBatch.AppSessions) < 2 {
				t.Fatalf("expected closed screen_on and foreground sessions, got %+v", tr.lastBatch.AppSessions)
			}
			pending, maxID, err := st.LoadPending(ctx, user.DeviceID, signer)
			if err != nil {
				t.Fatalf("LoadPending: %v", err)
			}
			if maxID != 0 || len(pending.Heartbeats) != 0 {
				t.Fatalf("expected pending queue acked after upload, got maxID=%d pending=%+v", maxID, pending)
			}
		})
	}
}

func TestWaitForHealthy(t *testing.T) {
	t.Run("returns immediately when already healthy", func(t *testing.T) {
		calls := 0
		got := WaitForHealthy(context.Background(), time.Second, 10*time.Millisecond, func() HealthStatus {
			calls++
			return HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}
		})
		if calls != 1 || !got.MediaHelperOK || !got.WindowTrackerOK {
			t.Fatalf("calls=%d got=%+v, want 1 call and healthy", calls, got)
		}
	})

	t.Run("waits until helpers become healthy", func(t *testing.T) {
		calls := 0
		got := WaitForHealthy(context.Background(), time.Second, 5*time.Millisecond, func() HealthStatus {
			calls++
			if calls < 3 {
				return HealthStatus{SessionMonitorOK: true, MediaHelperOK: false, WindowTrackerOK: false, ServiceWatchdogOK: true}
			}
			return HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}
		})
		if calls != 3 || !got.MediaHelperOK || !got.WindowTrackerOK {
			t.Fatalf("calls=%d got=%+v, want 3 calls and healthy", calls, got)
		}
	})

	t.Run("returns unhealthy status on timeout", func(t *testing.T) {
		got := WaitForHealthy(context.Background(), 30*time.Millisecond, 5*time.Millisecond, func() HealthStatus {
			return HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: false, ServiceWatchdogOK: true}
		})
		if !got.MediaHelperOK || got.WindowTrackerOK {
			t.Fatalf("got=%+v, want MediaHelperOK=true WindowTrackerOK=false", got)
		}
	})

	t.Run("returns immediately when context cancels", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got := WaitForHealthy(ctx, time.Second, 10*time.Millisecond, func() HealthStatus {
			return HealthStatus{SessionMonitorOK: true, MediaHelperOK: false, WindowTrackerOK: false, ServiceWatchdogOK: true}
		})
		if got.MediaHelperOK || got.WindowTrackerOK {
			t.Fatalf("got=%+v, want unhealthy status on canceled context", got)
		}
	})
}

func TestWithDeviceLockSerializesDeviceCalls(t *testing.T) {
	coord := New(config.Config{}, PlatformInfo{}, &fakeClock{}, nil, nil, nil, nil)
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := coord.WithDeviceLock(context.Background(), "dev-lock-1", func() error {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
				inFlight.Add(-1)
				return nil
			}); err != nil {
				t.Errorf("WithDeviceLock returned error: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent holders for same device = %d, want 1", got)
	}
}

func TestDeviceLockRespectsContextDeadline(t *testing.T) {
	user := config.MonitoredUser{
		Username:    "alex",
		AccountID:   "1001",
		DeviceID:    "pc-lock-timeout",
		DeviceLabel: "Alex Laptop",
	}
	coord := New(config.Config{}, PlatformInfo{}, &fakeClock{}, nil, nil, nil, nil)

	locked := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		if err := coord.WithDeviceLock(context.Background(), user.DeviceID, func() error {
			close(locked)
			<-release
			return nil
		}); err != nil {
			t.Errorf("holder WithDeviceLock: %v", err)
		}
	}()
	<-locked

	start := time.Now()
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer lockCancel()
	err := coord.WithDeviceLock(lockCtx, user.DeviceID, func() error {
		t.Errorf("WithDeviceLock ran callback despite expired context")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WithDeviceLock err = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("WithDeviceLock took %v to return on expired context", elapsed)
	}

	start = time.Now()
	lifeCtx, lifeCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer lifeCancel()
	err = coord.HandleLifecycleTransition(lifeCtx, user, "sleep", HealthStatus{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("HandleLifecycleTransition err = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("HandleLifecycleTransition took %v to return on expired context", elapsed)
	}

	close(release)
	<-holderDone
}

func TestCloseAndFlushUserPersistsWithoutUpload(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = st.Close()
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
		ClientCertPEM:         "/c.crt",
		ClientKeyPEM:          "/c.key",
		ReportIntervalMinutes: 15,
		StateDir:              t.TempDir(),
		MonitoredUsers:        []config.MonitoredUser{user},
	}
	eng := tracker.NewEngine(map[string]string{user.AccountID: user.DeviceID})
	clk := &fakeClock{wallMs: 1_700_000_000_000, bootMs: 10_000, bootID: "boot-1"}
	eng.SetScreenActive(user.AccountID, true, clk.wallMs)
	eng.SetForeground(user.AccountID, "firefox", "Firefox", clk.wallMs)
	clk.wallMs += 30_000
	clk.bootMs += 30_000

	tr := &fakeTransport{pingResp: wire.PingResponse{ServerTimeMs: clk.wallMs}}
	coord := New(cfg, PlatformInfo{AppVersion: "1.0.0", Platform: "linux"}, clk, eng, st, tr, map[string]crypto.Signer{user.DeviceID: signer})

	ctx := context.Background()
	if err := coord.CloseAndFlushUser(ctx, user, "sleep", HealthStatus{SessionMonitorOK: true, MediaHelperOK: true, WindowTrackerOK: true, ServiceWatchdogOK: true}); err != nil {
		t.Fatalf("CloseAndFlushUser: %v", err)
	}
	if tr.pingCnt != 0 || tr.uploadCnt != 0 {
		t.Fatalf("expected no network calls during CloseAndFlushUser, got ping=%d upload=%d", tr.pingCnt, tr.uploadCnt)
	}
	pending, maxID, err := st.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if maxID == 0 || len(pending.Heartbeats) != 1 || pending.Heartbeats[0].Source != "sleep" {
		t.Fatalf("expected persisted sleep heartbeat in SQLite, got maxID=%d heartbeats=%+v", maxID, pending.Heartbeats)
	}
	if len(pending.AppSessions) < 2 {
		t.Fatalf("expected closed screen_on and foreground sessions in SQLite, got %+v", pending.AppSessions)
	}
}
