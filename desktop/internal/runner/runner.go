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
	deviceMu          map[string]chan struct{}
	deviceIntervals   map[string]int
	lastSyncMs        map[string]int64
	lastSyncOK        map[string]bool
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
		deviceMu:        make(map[string]chan struct{}),
		deviceIntervals: intervals,
		lastSyncMs:      make(map[string]int64),
		lastSyncOK:      make(map[string]bool),
	}
}

// LastSyncStatus returns the coarse last sync timestamp and success boolean for deviceID.
func (c *Coordinator) LastSyncStatus(deviceID string) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSyncMs[deviceID], c.lastSyncOK[deviceID]
}

func (c *Coordinator) recordSyncStatus(deviceID string, ok bool) {
	c.mu.Lock()
	c.lastSyncMs[deviceID] = c.sysClock.WallNowMs()
	c.lastSyncOK[deviceID] = ok
	c.mu.Unlock()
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

func (c *Coordinator) deviceLockChan(deviceID string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deviceMu == nil {
		c.deviceMu = make(map[string]chan struct{})
	}
	ch, ok := c.deviceMu[deviceID]
	if !ok {
		ch = make(chan struct{}, 1)
		c.deviceMu[deviceID] = ch
	}
	return ch
}

func (c *Coordinator) lockDevice(ctx context.Context, deviceID string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := c.deviceLockChan(deviceID)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// WithDeviceLock runs fn while holding the per-device lock for deviceID.
// It returns ctx.Err() if ctx ends before the lock is available.
func (c *Coordinator) WithDeviceLock(ctx context.Context, deviceID string, fn func() error) error {
	unlock, err := c.lockDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// FlushAndRecord serializes clock jump checks, session chunking, and sealed SQLite storage.
func (c *Coordinator) FlushAndRecord(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
	extraAlerts []string,
) error {
	unlock, err := c.lockDevice(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	defer unlock()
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
	unlock, err := c.lockDevice(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	defer unlock()
	err = c.syncUserLocked(ctx, user)
	c.recordSyncStatus(user.DeviceID, err == nil)
	return err
}

func (c *Coordinator) syncUserLocked(ctx context.Context, user config.MonitoredUser) error {
	signer := c.signers[user.DeviceID]
	if signer == nil {
		return fmt.Errorf("no signer configured for device %s", user.DeviceID)
	}

	// 1. Send a live signed ping to check reachability and detect BIOS/RTC clock drift.
	if err := c.store.EnsureInitialSeal(ctx, user.DeviceID, signer); err != nil {
		return err
	}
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

	// 2. Retry any held rows first (before new rows advance the server's last_reported_point_ms).
	const maxSyncChunksPerCall = 50
	var (
		heldRemains      bool
		heldRemainingIDs []int64
		heldRejectStatus int
		heldErr          error
	)
	for chunk := 0; chunk < maxSyncChunksPerCall; chunk++ {
		heldBatch, heldMaxID, err := c.store.LoadPendingByHeld(ctx, user.DeviceID, true, signer)
		if err != nil {
			return err
		}
		if !heldBatch.HasTelemetry() {
			break
		}
		heldRes, uploadErr := c.uploadPendingBatch(ctx, user, heldBatch, heldMaxID, "held", signer)
		if uploadErr == nil {
			if heldRes.ReportIntervalMinutes > 0 {
				c.applyServerReportInterval(ctx, user.DeviceID, heldRes.ReportIntervalMinutes)
			}
			if ackErr := c.ackRowIDsBestEffort(ctx, user.DeviceID, heldBatch.AllRowIDs, signer); ackErr != nil {
				return ackErr
			}
			if !heldBatch.HasMore {
				break
			}
			continue
		}
		kind, statusCode := classifyReportError(uploadErr)
		switch kind {
		case rejectionTransient:
			return uploadErr
		case rejectionBackdated, rejectionFuture, rejectionOther409:
			handled, _, rescueErr := c.rescueTimestampConflict(
				ctx, user, heldBatch, true, pingResp.LastReportedPointMs, pingResp.ServerTimeMs, signer,
			)
			if rescueErr != nil && !handled {
				// Continue to fresh rows so permanently invalid held rows do not block current telemetry.
				heldErr = rescueErr
			}
			if handled && heldBatch.HasMore {
				continue
			}
		case rejectionHoldable:
			remIDs, rescueErr := c.rescueBatchByCategory(ctx, user, heldBatch, signer)
			if rescueErr != nil {
				return rescueErr
			}
			if len(remIDs) > 0 {
				heldRemains = true
				heldRemainingIDs = remIDs
				heldRejectStatus = statusCode
				heldErr = uploadErr
			}
		}
		break
	}

	// 3. Drain fresh (non-held) rows in bounded chunks so large offline queues stay under the server limit.
	for chunk := 0; chunk < maxSyncChunksPerCall; chunk++ {
		freshBatch, freshMaxID, err := c.store.LoadPendingByHeld(ctx, user.DeviceID, false, signer)
		if err != nil {
			return err
		}
		if freshMaxID == 0 && !freshBatch.SealViolated {
			if chunk == 0 && heldRemains {
				return heldErr
			}
			return nil
		}

		freshRes, uploadErr := c.uploadPendingBatch(ctx, user, freshBatch, freshMaxID, "fresh", signer)
		if uploadErr == nil {
			if freshRes.ReportIntervalMinutes > 0 {
				c.applyServerReportInterval(ctx, user.DeviceID, freshRes.ReportIntervalMinutes)
			}
			if err := c.ackRowIDsBestEffort(ctx, user.DeviceID, freshBatch.AllRowIDs, signer); err != nil {
				return err
			}
			if freshMaxID == 0 && freshBatch.SealViolated {
				if err := c.resealBestEffort(ctx, user.DeviceID, signer); err != nil {
					return err
				}
			}
			// Only telemetry batches advance the server cursor.
			// Keep held rows when an alert-only batch succeeds.
			if freshBatch.HasTelemetry() && heldRemains && len(heldRemainingIDs) > 0 {
				c.dropHeldAndRecordAlert(ctx, user.DeviceID, heldRemainingIDs, heldRejectStatus, signer)
				heldRemains = false
				heldRemainingIDs = nil
			}
			if !freshBatch.HasMore {
				if !freshBatch.HasTelemetry() && heldRemains {
					return heldErr
				}
				return nil
			}
			continue
		}

		kind, statusCode := classifyReportError(uploadErr)
		switch kind {
		case rejectionTransient:
			return uploadErr
		case rejectionBackdated, rejectionFuture, rejectionOther409:
			handled, advancedCursor, rescueErr := c.rescueTimestampConflict(
				ctx, user, freshBatch, false, pingResp.LastReportedPointMs, pingResp.ServerTimeMs, signer,
			)
			if advancedCursor && heldRemains && len(heldRemainingIDs) > 0 {
				c.dropHeldAndRecordAlert(ctx, user.DeviceID, heldRemainingIDs, heldRejectStatus, signer)
				heldRemains = false
				heldRemainingIDs = nil
			}
			if handled {
				if !freshBatch.HasMore {
					return nil
				}
				continue
			}
			if rescueErr != nil {
				return rescueErr
			}
			return uploadErr
		case rejectionHoldable:
			// New rows were also rejected: hold them instead of dropping existing held rows.
			teleIDs := telemetryRowIDs(freshBatch)
			if len(teleIDs) > 0 {
				nowWall := c.sysClock.WallNowMs()
				holdCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				pruned, holdErr := c.store.MarkRowsHeld(holdCtx, user.DeviceID, teleIDs, nowWall, signer)
				cancel()
				if holdErr != nil {
					return fmt.Errorf("hold rejected batch (HTTP %d): %w", statusCode, holdErr)
				}
				if pruned > 0 {
					// Ignore store errors on this best-effort audit alert because the primary upload error takes precedence.
					_ = c.store.AppendTelemetry(
						ctx, user.DeviceID, tracker.Snapshot{}, nil,
						[]string{fmt.Sprintf("held_rows_expired_http_%d", statusCode)},
						signer, nowWall,
					)
				}
			}
			return uploadErr
		default:
			return uploadErr
		}
	}
	return nil
}

type rejectionKind int

const (
	rejectionTransient rejectionKind = iota
	rejectionHoldable
	rejectionBackdated
	rejectionFuture
	rejectionOther409
)

func classifyReportError(err error) (rejectionKind, int) {
	var httpErr *syncclient.HTTPError
	if !errors.As(err, &httpErr) {
		return rejectionTransient, 0
	}
	code := httpErr.StatusCode
	switch code {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return rejectionHoldable, code
	case http.StatusConflict:
		lower := strings.ToLower(httpErr.Body)
		if strings.Contains(lower, "sequence") ||
			strings.Contains(lower, "replay") ||
			strings.Contains(lower, "clock drift") ||
			strings.Contains(lower, "clock skew") ||
			strings.Contains(lower, "sent_at_ms") {
			return rejectionTransient, code
		}
		if strings.Contains(lower, "past data") ||
			strings.Contains(lower, "older than") ||
			strings.Contains(lower, "backdated") {
			return rejectionBackdated, code
		}
		if strings.Contains(lower, "future") {
			return rejectionFuture, code
		}
		return rejectionOther409, code
	default:
		return rejectionTransient, code
	}
}

func (c *Coordinator) uploadPendingBatch(
	ctx context.Context,
	user config.MonitoredUser,
	pending store.PendingBatch,
	maxRowID int64,
	tag string,
	signer crypto.Signer,
) (wire.ReportResponse, error) {
	nowWall := c.sysClock.WallNowMs()
	batch := wire.ReportBatch{
		BatchID:         fmt.Sprintf("%s-%s-%d-%d", user.DeviceID, tag, nowWall, maxRowID),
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
		return wire.ReportResponse{}, err
	}
	return c.client.UploadReport(ctx, batch, repSeq, signer)
}

func (c *Coordinator) ackRowIDsBestEffort(ctx context.Context, deviceID string, rowIDs []int64, signer crypto.Signer) error {
	if len(rowIDs) == 0 {
		return nil
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return c.store.AckRowIDs(ackCtx, deviceID, rowIDs, signer)
}

func (c *Coordinator) resealBestEffort(ctx context.Context, deviceID string, signer crypto.Signer) error {
	resealCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return c.store.Reseal(resealCtx, deviceID, signer)
}

func telemetryRowIDs(b store.PendingBatch) []int64 {
	var out []int64
	for _, kind := range []string{"app", "pip", "media", "hotspot", "heartbeat"} {
		out = append(out, b.RowIDs[kind]...)
	}
	return out
}

func (c *Coordinator) dropHeldAndRecordAlert(ctx context.Context, deviceID string, rowIDs []int64, statusCode int, signer crypto.Signer) {
	dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	dropped, dropErr := c.store.DropHeldTelemetry(dropCtx, deviceID, rowIDs, signer)
	cancel()
	if dropErr == nil && dropped > 0 {
		// Ignore store errors on this best-effort audit alert because the primary drop already committed.
		_ = c.store.AppendTelemetry(
			ctx, deviceID, tracker.Snapshot{}, nil,
			[]string{fmt.Sprintf("batch_quarantined_http_%d", statusCode)},
			signer, c.sysClock.WallNowMs(),
		)
	}
}

// rescueBatchByCategory uploads each non-empty telemetry category separately so one bad
// category (for example pip or hotspot) does not prevent valid screen/app sessions from landing.
// It returns any remaining unaccepted telemetry row IDs.
func (c *Coordinator) rescueBatchByCategory(
	ctx context.Context,
	user config.MonitoredUser,
	held store.PendingBatch,
	signer crypto.Signer,
) ([]int64, error) {
	type categorySlice struct {
		name   string
		batch  store.PendingBatch
		rowIDs []int64
	}
	var slices []categorySlice
	if len(held.AppSessions) > 0 {
		slices = append(slices, categorySlice{
			name:   "app",
			batch:  store.PendingBatch{AppSessions: held.AppSessions},
			rowIDs: held.RowIDs["app"],
		})
	}
	if len(held.Heartbeats) > 0 {
		slices = append(slices, categorySlice{
			name:   "heartbeat",
			batch:  store.PendingBatch{Heartbeats: held.Heartbeats},
			rowIDs: held.RowIDs["heartbeat"],
		})
	}
	if len(held.MediaSessions) > 0 {
		slices = append(slices, categorySlice{
			name:   "media",
			batch:  store.PendingBatch{MediaSessions: held.MediaSessions},
			rowIDs: held.RowIDs["media"],
		})
	}
	if len(held.PipSessions) > 0 {
		slices = append(slices, categorySlice{
			name:   "pip",
			batch:  store.PendingBatch{PipSessions: held.PipSessions},
			rowIDs: held.RowIDs["pip"],
		})
	}
	if len(held.HotspotSessions) > 0 {
		slices = append(slices, categorySlice{
			name:   "hotspot",
			batch:  store.PendingBatch{HotspotSessions: held.HotspotSessions},
			rowIDs: held.RowIDs["hotspot"],
		})
	}
	// If only one category was present, the full-batch upload already tested it.
	if len(slices) <= 1 {
		return telemetryRowIDs(held), nil
	}

	var remaining []int64
	for _, sl := range slices {
		maxID := int64(0)
		for _, id := range sl.rowIDs {
			if id > maxID {
				maxID = id
			}
		}
		resp, err := c.uploadPendingBatch(ctx, user, sl.batch, maxID, "rescue-"+sl.name, signer)
		if err == nil {
			if resp.ReportIntervalMinutes > 0 {
				c.applyServerReportInterval(ctx, user.DeviceID, resp.ReportIntervalMinutes)
			}
			if ackErr := c.ackRowIDsBestEffort(ctx, user.DeviceID, sl.rowIDs, signer); ackErr != nil {
				return nil, ackErr
			}
			continue
		}
		kind, _ := classifyReportError(err)
		if kind == rejectionTransient {
			return nil, err
		}
		remaining = append(remaining, sl.rowIDs...)
	}
	return remaining, nil
}

// rescueTimestampConflict drops only out-of-window telemetry rows (preserving alerts) and retries
// remaining valid rows once. It returns handled=true when the conflict was resolved, and
// advancedCursor=true only when a retry upload actually succeeded on the server.
func (c *Coordinator) rescueTimestampConflict(
	ctx context.Context,
	user config.MonitoredUser,
	batch store.PendingBatch,
	held bool,
	lastReportedPointMs int64,
	serverTimeMs int64,
	signer crypto.Signer,
) (handled bool, advancedCursor bool, err error) {
	teleIDs := telemetryRowIDs(batch)
	var minMs, maxMs int64
	if lastReportedPointMs > 0 {
		minMs = lastReportedPointMs
	}
	if serverTimeMs > 0 {
		maxMs = serverTimeMs + clock.DefaultThresholdMs
	}

	nowWall := c.sysClock.WallNowMs()
	if minMs > 0 || maxMs > 0 {
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		dropped, dropErr := c.store.DropOutOfWindowRows(dropCtx, user.DeviceID, teleIDs, minMs, maxMs, signer)
		cancel()
		if dropErr != nil {
			return false, false, fmt.Errorf("filter out-of-window rows (HTTP 409): %w", dropErr)
		}
		if dropped > 0 {
			// Ignore store errors on this best-effort audit alert because out-of-window rows were already removed.
			_ = c.store.AppendTelemetry(
				ctx, user.DeviceID, tracker.Snapshot{}, nil,
				[]string{"batch_quarantined_http_409"},
				signer, nowWall,
			)
			// Reload remaining in-window rows and retry once.
			reloaded, maxID, loadErr := c.store.LoadPendingByHeld(ctx, user.DeviceID, held, signer)
			if loadErr != nil {
				return false, false, loadErr
			}
			if reloaded.HasTelemetry() {
				resp, retryErr := c.uploadPendingBatch(ctx, user, reloaded, maxID, "rescue-409", signer)
				if retryErr == nil {
					if resp.ReportIntervalMinutes > 0 {
						c.applyServerReportInterval(ctx, user.DeviceID, resp.ReportIntervalMinutes)
					}
					if ackErr := c.ackRowIDsBestEffort(ctx, user.DeviceID, reloaded.AllRowIDs, signer); ackErr != nil {
						return false, false, ackErr
					}
					return true, true, nil
				}
				retryKind, _ := classifyReportError(retryErr)
				if retryKind == rejectionTransient {
					return false, false, retryErr
				}
				teleIDs = telemetryRowIDs(reloaded)
			} else {
				return true, false, nil
			}
		}
	}

	// The timestamp window could not isolate the rejected rows. Quarantine the rejected telemetry rows and keep any security alerts.
	if len(teleIDs) > 0 {
		if ackErr := c.ackRowIDsBestEffort(ctx, user.DeviceID, teleIDs, signer); ackErr != nil {
			return false, false, fmt.Errorf("quarantine rejected batch (HTTP 409): %w", ackErr)
		}
		// Ignore store errors on this best-effort audit alert because the rejected rows were already quarantined.
		_ = c.store.AppendTelemetry(
			ctx, user.DeviceID, tracker.Snapshot{}, nil,
			[]string{"batch_quarantined_http_409"},
			signer, nowWall,
		)
	}
	return false, false, nil
}

// CloseAndFlushUser closes open intervals for user and records a lifecycle heartbeat to SQLite without uploading.
func (c *Coordinator) CloseAndFlushUser(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
) error {
	unlock, err := c.lockDevice(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	defer unlock()

	nowWall := c.sysClock.WallNowMs()
	c.engine.CloseUserSession(user.AccountID, nowWall)
	return c.flushAndRecordLocked(ctx, user, source, health, nil)
}

// HandleLifecycleTransition closes open user intervals, writes a clean lifecycle heartbeat
// ("shutdown", "sleep", or "user_logout"), and attempts a best-effort upload before exit.
func (c *Coordinator) HandleLifecycleTransition(
	ctx context.Context,
	user config.MonitoredUser,
	source string,
	health HealthStatus,
) error {
	unlock, err := c.lockDevice(ctx, user.DeviceID)
	if err != nil {
		return err
	}
	defer unlock()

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
