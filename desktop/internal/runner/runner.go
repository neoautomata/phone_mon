// Package runner coordinates clock checks, serialized session flushes, SQLite buffering,
// and signed mTLS uploads for all allowlisted desktop users.
package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"phone_mon/desktop/internal/clock"
	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/wire"
)

// PlatformInfo describes the host OS and agent version reported in heartbeats.
type PlatformInfo struct {
	AppVersion  string
	DeviceModel string
	Platform    string // "linux" or "windows"
	OSVersion   string
}

// HealthStatus reports live capability status for one monitored desktop user.
type HealthStatus struct {
	SessionMonitorOK  bool
	MediaHelperOK     bool
	WindowTrackerOK   bool
	ServiceWatchdogOK bool
}

// WaitForHealthy polls check until MediaHelperOK and WindowTrackerOK are both true,
// timeout elapses, or ctx ends. It returns the last observed HealthStatus.
func WaitForHealthy(
	ctx context.Context,
	timeout time.Duration,
	pollInterval time.Duration,
	check func() HealthStatus,
) HealthStatus {
	h := check()
	if (h.MediaHelperOK && h.WindowTrackerOK) || timeout <= 0 {
		return h
	}
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return check()
		case <-deadline.C:
			return check()
		case <-ticker.C:
			h = check()
			if h.MediaHelperOK && h.WindowTrackerOK {
				return h
			}
		}
	}
}

// SystemClock provides wall time, boot time (advancing during sleep/hibernate), and boot ID.
type SystemClock interface {
	WallNowMs() int64
	BootNowMs() int64
	BootID() string
}

// Transport abstracts phonemon-server /ingest/v1 calls for deterministic testing.
type Transport interface {
	Ping(ctx context.Context, deviceID string, seq uint64, signer crypto.Signer) (wire.PingResponse, error)
	UploadReport(ctx context.Context, batch wire.ReportBatch, seq uint64, signer crypto.Signer) (wire.ReportResponse, error)
}

// Coordinator manages telemetry persistence and upload for allowlisted users.
type Coordinator struct {
	cfg      config.Config
	platform PlatformInfo
	sysClock SystemClock
	engine   *tracker.Engine
	store    *store.Store
	client   Transport
	signers  map[string]crypto.Signer // deviceID -> Signer

	mu                sync.Mutex
	deviceMu          map[string]*sync.Mutex
	deviceIntervals   map[string]int
	onIntervalChanged func(deviceID string, minutes int)
}

// New creates a Coordinator with explicit injected dependencies.
func New(
	cfg config.Config,
	platform PlatformInfo,
	sysClock SystemClock,
	engine *tracker.Engine,
	st *store.Store,
	client Transport,
	signers map[string]crypto.Signer,
) *Coordinator {
	intervals := make(map[string]int, len(cfg.MonitoredUsers))
	if st != nil {
		for _, u := range cfg.MonitoredUsers {
			if saved, err := st.LoadReportInterval(context.Background(), u.DeviceID); err == nil &&
				saved >= config.MinReportIntervalMinutes && saved <= config.MaxReportIntervalMinutes {
				intervals[u.DeviceID] = saved
			}
		}
	}
	return &Coordinator{
		cfg:             cfg,
		platform:        platform,
		sysClock:        sysClock,
		engine:          engine,
		store:           st,
		client:          client,
		signers:         signers,
		deviceMu:        make(map[string]*sync.Mutex),
		deviceIntervals: intervals,
	}
}

// SetIntervalChangedHook registers an optional callback invoked when the server updates a device's report interval.
func (c *Coordinator) SetIntervalChangedHook(fn func(deviceID string, minutes int)) {
	c.mu.Lock()
	c.onIntervalChanged = fn
	c.mu.Unlock()
}

// EffectiveReportInterval returns the active report interval in minutes for deviceID.
func (c *Coordinator) EffectiveReportInterval(deviceID string) int {
	c.mu.Lock()
	interval := c.deviceIntervals[deviceID]
	c.mu.Unlock()
	if interval >= config.MinReportIntervalMinutes && interval <= config.MaxReportIntervalMinutes {
		return interval
	}
	if c.cfg.ReportIntervalMinutes >= config.MinReportIntervalMinutes && c.cfg.ReportIntervalMinutes <= config.MaxReportIntervalMinutes {
		return c.cfg.ReportIntervalMinutes
	}
	return config.DefaultReportIntervalMinutes
}

func (c *Coordinator) applyServerReportInterval(ctx context.Context, deviceID string, minutes int) {
	if minutes < config.MinReportIntervalMinutes || minutes > config.MaxReportIntervalMinutes {
		return
	}
	c.mu.Lock()
	prev := c.deviceIntervals[deviceID]
	changed := prev != minutes
	c.deviceIntervals[deviceID] = minutes
	hook := c.onIntervalChanged
	c.mu.Unlock()
	if !changed {
		return
	}
	if c.store != nil {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		// Best-effort persistence because the in-memory interval is already active.
		_ = c.store.SaveReportInterval(saveCtx, deviceID, minutes)
		cancel()
	}
	if hook != nil {
		hook(deviceID, minutes)
	}
}

func (c *Coordinator) deviceLock(deviceID string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deviceMu == nil {
		c.deviceMu = make(map[string]*sync.Mutex)
	}
	m, ok := c.deviceMu[deviceID]
	if !ok {
		m = &sync.Mutex{}
		c.deviceMu[deviceID] = m
	}
	return m
}

// FlushAndRecord serializes clock jump checks, session chunking, and sealed SQLite storage.
func (c *Coordinator) FlushAndRecord(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
	extraAlerts []string,
) error {
	devMu := c.deviceLock(user.DeviceID)
	devMu.Lock()
	defer devMu.Unlock()
	return c.flushAndRecordLocked(ctx, user, source, health, extraAlerts)
}

func (c *Coordinator) flushAndRecordLocked(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
	extraAlerts []string,
) error {
	signer := c.signers[user.DeviceID]
	if signer == nil {
		return fmt.Errorf("no signer configured for device %s", user.DeviceID)
	}
	nowWall := c.sysClock.WallNowMs()
	nowBoot := c.sysClock.BootNowMs()
	bootID := c.sysClock.BootID()

	var alerts []string
	alerts = append(alerts, extraAlerts...)

	prevBL, err := c.store.LoadClockBaseline(ctx, user.DeviceID)
	if err != nil {
		return fmt.Errorf("load clock baseline: %w", err)
	}
	res := clock.CheckJump(prevBL, nowWall, nowBoot, bootID, clock.DefaultThresholdMs)
	alerts = append(alerts, res.Alerts...)

	snap := c.engine.FlushAndChunk(user.DeviceID, nowWall)
	hb := &wire.Heartbeat{
		DeviceID:                  user.DeviceID,
		TimestampMs:               nowWall,
		UsageAccessGranted:        health.SessionMonitorOK,
		NotificationAccessGranted: health.MediaHelperOK,
		AccessibilityEnabled:      health.WindowTrackerOK,
		BatteryOptIgnored:         health.ServiceWatchdogOK,
		AppVersion:                c.platform.AppVersion,
		AndroidSDK:                0,
		DeviceModel:               c.platform.DeviceModel,
		ReportIntervalMinutes:     c.EffectiveReportInterval(user.DeviceID),
		Source:                    source,
		DeviceClass:               "desktop",
		Platform:                  c.platform.Platform,
		OSVersion:                 c.platform.OSVersion,
	}
	if err := c.store.AppendTelemetry(ctx, user.DeviceID, snap, hb, alerts, signer, nowWall); err != nil {
		return err
	}
	if err := c.store.SaveClockBaseline(ctx, user.DeviceID, res.UpdatedBaseline); err != nil {
		return fmt.Errorf("save clock baseline: %w", err)
	}
	return nil
}

// SyncUser pings phonemon-server (auditing BIOS/RTC drift) and uploads any pending sealed batch.
func (c *Coordinator) SyncUser(ctx context.Context, user config.MonitoredUser) error {
	devMu := c.deviceLock(user.DeviceID)
	devMu.Lock()
	defer devMu.Unlock()
	return c.syncUserLocked(ctx, user)
}

func (c *Coordinator) syncUserLocked(ctx context.Context, user config.MonitoredUser) error {
	signer := c.signers[user.DeviceID]
	if signer == nil {
		return fmt.Errorf("no signer configured for device %s", user.DeviceID)
	}

	// 1. Send a live signed ping to check reachability and detect BIOS/RTC clock drift.
	pingSeq, err := c.store.NextSeq(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	pingResp, pingErr := c.client.Ping(ctx, user.DeviceID, pingSeq, signer)
	if pingErr != nil {
		var httpErr *syncclient.HTTPError
		if errors.As(pingErr, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
			// Ignore store errors on this best-effort audit alert because pingErr takes precedence.
			_ = c.store.AppendTelemetry(
				ctx, user.DeviceID, tracker.Snapshot{}, nil,
				[]string{"server_ping_rejected_clock_or_sig"}, signer, c.sysClock.WallNowMs(),
			)
		}
		return pingErr
	}
	if pingResp.ReportIntervalMinutes > 0 {
		c.applyServerReportInterval(ctx, user.DeviceID, pingResp.ReportIntervalMinutes)
	}
	if driftAlert, drifted := clock.CheckServerDrift(c.sysClock.WallNowMs(), pingResp.ServerTimeMs, clock.DefaultThresholdMs); drifted {
		if err := c.store.AppendTelemetry(
			ctx, user.DeviceID, tracker.Snapshot{}, nil,
			[]string{driftAlert}, signer, c.sysClock.WallNowMs(),
		); err != nil {
			return fmt.Errorf("record server drift alert: %w", err)
		}
	}

	// 2. Load pending sealed rows and upload as one signed batch.
	pending, maxRowID, err := c.store.LoadPending(ctx, user.DeviceID, signer)
	if err != nil {
		return err
	}
	if maxRowID == 0 && !pending.SealViolated {
		return nil
	}

	nowWall := c.sysClock.WallNowMs()
	batch := wire.ReportBatch{
		BatchID:         fmt.Sprintf("%s-%d-%d", user.DeviceID, nowWall, maxRowID),
		DeviceID:        user.DeviceID,
		DeviceLabel:     user.DeviceLabel,
		SentAtMs:        nowWall,
		AppSessions:     pending.AppSessions,
		PipSessions:     pending.PipSessions,
		MediaSessions:   pending.MediaSessions,
		HotspotSessions: pending.HotspotSessions,
		Heartbeats:      pending.Heartbeats,
		IntegrityAlerts: trimAlerts(pending.Alerts, 16),
	}
	if batch.AppSessions == nil {
		batch.AppSessions = []wire.AppSession{}
	}
	if batch.PipSessions == nil {
		batch.PipSessions = []wire.PipSession{}
	}
	if batch.MediaSessions == nil {
		batch.MediaSessions = []wire.MediaSession{}
	}

	repSeq, err := c.store.NextSeq(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	repResp, err := c.client.UploadReport(ctx, batch, repSeq, signer)
	if err != nil {
		var httpErr *syncclient.HTTPError
		if errors.As(err, &httpErr) &&
			(httpErr.StatusCode == http.StatusConflict ||
				httpErr.StatusCode == http.StatusBadRequest ||
				httpErr.StatusCode == http.StatusUnprocessableEntity) {
			// Quarantine rejected batch rows so future reports never enter a retry loop.
			if maxRowID > 0 {
				ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				ackErr := c.store.AckPendingUpTo(ackCtx, user.DeviceID, maxRowID, signer)
				cancel()
				if ackErr != nil {
					return fmt.Errorf("quarantine rejected batch (HTTP %d): %w", httpErr.StatusCode, ackErr)
				}
			}
			// Ignore store errors on this best-effort quarantine alert because err takes precedence.
			_ = c.store.AppendTelemetry(
				ctx, user.DeviceID, tracker.Snapshot{}, nil,
				[]string{fmt.Sprintf("batch_quarantined_http_%d", httpErr.StatusCode)},
				signer, nowWall,
			)
		}
		return err
	}
	if repResp.ReportIntervalMinutes > 0 {
		c.applyServerReportInterval(ctx, user.DeviceID, repResp.ReportIntervalMinutes)
	}
	if maxRowID == 0 {
		return nil
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return c.store.AckPendingUpTo(ackCtx, user.DeviceID, maxRowID, signer)
}

// HandleLifecycleTransition closes open user intervals, writes a clean lifecycle heartbeat
// ("shutdown", "sleep", or "user_logout"), and attempts a best-effort upload before exit.
func (c *Coordinator) HandleLifecycleTransition(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
) error {
	devMu := c.deviceLock(user.DeviceID)
	devMu.Lock()
	defer devMu.Unlock()

	nowWall := c.sysClock.WallNowMs()
	c.engine.CloseUserSession(user.AccountID, nowWall)
	if err := c.flushAndRecordLocked(ctx, user, source, health, nil); err != nil {
		return err
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.syncUserLocked(syncCtx, user)
}

func isCriticalAlert(alert string) bool {
	return alert == "db_integrity_seal_mismatch" ||
		alert == "clock_edit_detected" ||
		strings.HasPrefix(alert, "bios_clock_jump_backward") ||
		strings.HasPrefix(alert, "clock_jump_backward") ||
		strings.HasPrefix(alert, "clock_jump_forward") ||
		strings.Contains(alert, "_seal_") ||
		strings.Contains(alert, "_clock_")
}

func trimAlerts(in []string, maxCount int) []string {
	if maxCount <= 0 || len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	deduped := make([]string, 0, len(in))
	for _, raw := range in {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if _, dup := seen[a]; dup {
			continue
		}
		seen[a] = struct{}{}
		deduped = append(deduped, a)
	}
	if len(deduped) <= maxCount {
		return deduped
	}

	var criticalIdx []int
	var otherIdx []int
	for i, a := range deduped {
		if isCriticalAlert(a) {
			criticalIdx = append(criticalIdx, i)
		} else {
			otherIdx = append(otherIdx, i)
		}
	}

	keep := make([]bool, len(deduped))
	if len(criticalIdx) >= maxCount {
		for _, idx := range criticalIdx[len(criticalIdx)-maxCount:] {
			keep[idx] = true
		}
	} else {
		for _, idx := range criticalIdx {
			keep[idx] = true
		}
		rem := maxCount - len(criticalIdx)
		for _, idx := range otherIdx[len(otherIdx)-rem:] {
			keep[idx] = true
		}
	}

	out := make([]string, 0, maxCount)
	for i, a := range deduped {
		if keep[i] {
			out = append(out, a)
		}
	}
	return out
}
